package kalan

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fcakyon/kalan/internal/browser"
	_ "modernc.org/sqlite"
)

func setupTestEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("GEMINI_HOME", "")
	t.Setenv("AGY_UNIFIED_LOGIN", "")
	return home
}

func chromeRoot(home string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Google", "Chrome")
	case "windows":
		return filepath.Join(home, "AppData", "Local", "Google", "Chrome", "User Data")
	default:
		return filepath.Join(home, ".config", "google-chrome")
	}
}

func writeTestLevelDB(t *testing.T, profileDir, origin, key, value string) {
	t.Helper()
	dir := filepath.Join(profileDir, "Local Storage", "leveldb")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	rawKey := append([]byte("_"+origin+"\x00\x01"), []byte(key)...)
	rawVal := append([]byte{1}, []byte(value)...)
	var wb bytes.Buffer
	binary.Write(&wb, binary.LittleEndian, uint64(1))
	binary.Write(&wb, binary.LittleEndian, uint32(1))
	wb.WriteByte(1)
	var tmp [binary.MaxVarintLen32]byte
	n := binary.PutUvarint(tmp[:], uint64(len(rawKey)))
	wb.Write(tmp[:n])
	wb.Write(rawKey)
	n = binary.PutUvarint(tmp[:], uint64(len(rawVal)))
	wb.Write(tmp[:n])
	wb.Write(rawVal)

	var logRec bytes.Buffer
	table := crc32.MakeTable(crc32.Castagnoli)
	crc := crc32.Update(0, table, []byte{1})
	crc = crc32.Update(crc, table, wb.Bytes())
	masked := ((crc >> 15) | (crc << 17)) + 0xa282ead8
	binary.Write(&logRec, binary.LittleEndian, masked)
	binary.Write(&logRec, binary.LittleEndian, uint16(wb.Len()))
	logRec.WriteByte(1)
	logRec.Write(wb.Bytes())
	if err := os.WriteFile(filepath.Join(dir, "000003.log"), logRec.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
}

func writeTestCookies(t *testing.T, profileDir string, now time.Time, rows [][4]string) {
	t.Helper()
	dbPath := filepath.Join(profileDir, "Network", "Cookies")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE meta (key TEXT, value TEXT); INSERT INTO meta VALUES ('version', '24'); CREATE TABLE cookies (host_key TEXT, name TEXT, path TEXT, expires_utc INTEGER, is_secure INTEGER, is_httponly INTEGER, value TEXT, encrypted_value BLOB);`); err != nil {
		t.Fatal(err)
	}
	expTime := now.Add(24 * time.Hour)
	if wall := time.Now().Add(24 * time.Hour); wall.After(expTime) {
		expTime = wall
	}
	exp := (expTime.Unix() + 11644473600) * 1_000_000
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO cookies VALUES (?, ?, ?, ?, 0, 1, ?, NULL)`, r[0], r[1], r[2], exp, r[3]); err != nil {
			t.Fatal(err)
		}
	}
}

func makeJWT(sub string, exp int64) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"sub":%q,"exp":%d}`, sub, exp)))
	return header + "." + payload + ".sig"
}

func TestOpenAIFetch(t *testing.T) {
	home := setupTestEnv(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	root := chromeRoot(home)
	badTok := makeJWT("bad", now.Add(time.Hour).Unix())
	expTok := makeJWT("exp", now.Add(-time.Hour).Unix())
	goodTok := makeJWT("good", now.Add(time.Hour).Unix())

	writeTestLevelDB(t, filepath.Join(root, "Default"), "https://platform.openai.com", "oai-auth:onboard", fmt.Sprintf(`{"accessToken":%q}`, expTok))
	writeTestLevelDB(t, filepath.Join(root, "Profile 1"), "https://platform.openai.com", "oai-auth:onboard", fmt.Sprintf(`{"accessToken":%q}`, badTok))
	writeTestLevelDB(t, filepath.Join(root, "Profile 2"), "https://platform.openai.com", "oai-auth:onboard", fmt.Sprintf(`{"accessToken":%q}`, goodTok))

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/dashboard/onboarding/login", func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer " + badTok:
			w.WriteHeader(http.StatusUnauthorized)
		case "Bearer " + goodTok:
			fmt.Fprint(w, `{"user":{"session":{"sensitive_id":"sess-secret-token"}}}`)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	})
	mux.HandleFunc("/v1/dashboard/billing/credit_grants", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sess-secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprintf(w, `{"total_available":100,"grants":{"data":[
			{"id":"chatgpt_api_credits_promo_1","grant_amount":54,"used_amount":0.02,"effective_at":%d,"expires_at":%d},
			{"id":"chatgpt_api_credits_promo_sched","grant_amount":100,"used_amount":0,"effective_at":%d,"expires_at":%d,"is_scheduled":true},
			{"id":"chatgpt_api_credits_promo_exp","grant_amount":10,"used_amount":0,"effective_at":%d,"expires_at":%d},
			{"id":"paid_grant","grant_amount":50,"used_amount":0,"effective_at":%d,"expires_at":%d}
		]}}`,
			now.Add(-24*time.Hour).Unix(), now.Add(15*24*time.Hour).Unix(),
			now.Add(24*time.Hour).Unix(), now.Add(45*24*time.Hour).Unix(),
			now.Add(-10*24*time.Hour).Unix(), now.Add(-time.Hour).Unix(),
			now.Add(-24*time.Hour).Unix(), now.Add(30*24*time.Hour).Unix(),
		)
	})
	mux.HandleFunc("/backend-api/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Query().Get("account_id") != "acct-123" || r.Header.Get("ChatGPT-Account-Id") != "acct-123" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"active_until":"2027-01-06T00:00:00Z","will_renew":true}`)
	})
	mux.HandleFunc("/api/auth/session", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"accessToken":"chat-tok","account":{"id":"acct-123"}}`)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	writeTestCookies(t, filepath.Join(root, "Profile 2"), now, [][4]string{
		{".chatgpt.com", "__Secure-next-auth", "/", "cookie-val"},
	})
	f := creditFetcher{
		store:  browser.NewStore("default"),
		client: rewriteClient(srv),
	}
	credits, renewal, _, err := f.fetchCodex(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	if credits == nil || credits.Currency != "USD" || credits.Remaining != 53.98 || credits.Granted != 54 {
		t.Fatalf("unexpected OpenAI credits: %+v", credits)
	}
	if renewal != "2027-01-06" {
		t.Fatalf("expected renewal 2027-01-06, got %q", renewal)
	}
	if got, ok := parseOpenAIRenewal([]byte(`{"active_until":"2027-01-06T00:00:00Z","will_renew":false}`), now); !ok || got != "" {
		t.Fatalf("expected authoritative empty renewal when will_renew is false, got %q %v", got, ok)
	}
}

func TestMidnightUTCCalendarDate(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	origLocal := time.Local
	time.Local = time.FixedZone("EST", -5*3600)
	defer func() { time.Local = origLocal }()
	if got, ok := parseOpenAIRenewal([]byte(`{"active_until":"2027-01-06T00:00:00Z","will_renew":true}`), now); !ok || got != "2027-01-06" {
		t.Fatalf("expected UTC calendar date 2027-01-06, got %q %v", got, ok)
	}
}

func TestClaudeFetch(t *testing.T) {
	home := setupTestEnv(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	root := chromeRoot(home)
	writeTestCookies(t, filepath.Join(root, "Default"), now, [][4]string{
		{".platform.claude.com", "sessionKey", "/", "sk-ant-1"},
	})
	writeTestCookies(t, filepath.Join(root, "Profile 1"), now, [][4]string{
		{".platform.claude.com", "sessionKey", "/", "sk-ant-2"},
		{".claude.ai", "sessionKey", "/", "sk-ant-web"},
	})

	const (
		chatOrg   = "11111111-1111-4111-8111-111111111111"
		deniedOrg = "22222222-2222-4222-8222-222222222222"
		goodOrg   = "33333333-3333-4333-8333-333333333333"
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/organizations", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Cookie"), "sk-ant-1") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprintf(w, `[{"uuid":%q,"capabilities":["chat"]},{"uuid":%q,"capabilities":["api"]},{"uuid":%q,"capabilities":["api"]}]`, chatOrg, deniedOrg, goodOrg)
	})
	mux.HandleFunc("/api/organizations/"+deniedOrg+"/prepaid/credits", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	mux.HandleFunc("/api/organizations/"+goodOrg+"/prepaid/credits", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"currency":"USD","balance":{"credits":{"exponent":2}},"promo_tranches":[
			{"program_id":"subscription_api_credit","granted_amount_minor_units":5000,"remaining_amount_minor_units":0,"granted_at":"2026-12-01T00:00:00Z","expires_at":"2027-01-01T00:00:00Z"},
			{"program_id":"promo","granted_amount_minor_units":9000,"remaining_amount_minor_units":9000,"expires_at":"2027-01-01T00:00:00Z"}
		]}`)
	})
	mux.HandleFunc("/api/account", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"memberships":[{"organization":{"uuid":%q,"capabilities":["chat"]}}]}`, chatOrg)
	})
	mux.HandleFunc("/api/organizations/"+chatOrg+"/subscription_details", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"active","next_charge_date":"2027-01-22","plan_ending_at":null,"plan_ending_before":null}`)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	f := creditFetcher{
		store:  browser.NewStore("default"),
		client: rewriteClient(srv),
	}
	credits, renewal, _, err := f.fetchClaude(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	if credits == nil || credits.Remaining != 0 || credits.Granted != 50 || credits.Currency != "USD" {
		t.Fatalf("expected explicit zero Claude grant, got %+v", credits)
	}
	if renewal != "2027-01-22" {
		t.Fatalf("expected renewal 2027-01-22, got %q", renewal)
	}
	if got, ok := parseClaudeRenewal([]byte(`{"status":"active","next_charge_date":"2027-01-22","plan_ending_at":"2027-01-22"}`), now); !ok || got != "" {
		t.Fatalf("expected authoritative empty renewal for ending plan, got %q %v", got, ok)
	}
	// Unparseable non-empty expires_at must skip the tranche rather than make it non-expiring.
	items, err := parseClaudeCredits([]byte(`{"currency":"USD","promo_tranches":[{"program_id":"subscription_api_credit","granted_amount_minor_units":5000,"remaining_amount_minor_units":1000,"expires_at":"not-a-date"}]}`), now)
	if err != nil || len(items) != 0 {
		t.Fatalf("expected unparseable expiry to be skipped, got %+v %v", items, err)
	}
	// Sub-cent grants must never round down to Granted: 0, while combined grants >= 0.5c stay.
	if c := summarizeGrants([]grantItem{{currency: "USD", remaining: 0.004, granted: 0.004}}, now); c != nil {
		t.Fatalf("expected sub-cent grant to be skipped, got %+v", c)
	}
	if c := summarizeGrants([]grantItem{
		{currency: "USD", remaining: 0.004, granted: 0.004},
		{currency: "USD", remaining: 0.004, granted: 0.004},
	}, now); c == nil || c.Granted != 0.01 || c.Remaining != 0.01 {
		t.Fatalf("expected combined sub-cent grants to sum to 0.01, got %+v", c)
	}
	// A 500 on one profile must prevent another profile's inactive response from clearing renewal.
	errHome := setupTestEnv(t)
	writeTestCookies(t, filepath.Join(chromeRoot(errHome), "Default"), now, [][4]string{
		{".claude.ai", "sessionKey", "/", "sk-err"},
	})
	writeTestCookies(t, filepath.Join(chromeRoot(errHome), "Profile 1"), now, [][4]string{
		{".claude.ai", "sessionKey", "/", "sk-none"},
	})
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Cookie"), "sk-err") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if r.URL.Path == "/api/account" {
			fmt.Fprint(w, `{"memberships":[{"organization":{"uuid":"org-1","capabilities":["chat"]}}]}`)
			return
		}
		fmt.Fprint(w, `{"status":"canceled"}`)
	}))
	defer errSrv.Close()
	ef := creditFetcher{store: browser.NewStore("default"), client: rewriteClient(errSrv)}
	eProfiles, _ := ef.store.CookieProfiles(t.Context(), []string{"claude.ai"}, []string{"sessionKey"})
	if day, ok := ef.fetchClaudeRenewal(t.Context(), eProfiles, now); ok || day != "" {
		t.Fatalf("expected non-authoritative renewal after sibling 500, got %q %v", day, ok)
	}
}

func TestAntigravityFetch(t *testing.T) {
	home := setupTestEnv(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	root := chromeRoot(home)
	writeTestCookies(t, filepath.Join(root, "Default"), now, [][4]string{
		{".google.com", "SID", "/", "sid-nocredit"},
	})
	writeTestCookies(t, filepath.Join(root, "Profile 1"), now, [][4]string{
		{".google.com", "SID", "/", "sid-credit"},
	})

	envelope := func(inner string) string {
		b, _ := json.Marshal(inner)
		return ")]}'\n\n" + fmt.Sprintf(`[["wrb.fr","Ro0AYc",%s,null,null,null,"generic"]]`, b) + "\n"
	}
	creditBenefit := `[[[19,2,null,null,null,null,null,null,[1],[null,[1825588800,0],0,2,"",null,[["TRY",1200],["TRY",500,250000000],"billingAccounts/X"],null,null,null,null,null,null,null,null,22,[1794052800,0]]]]]`

	mux := http.NewServeMux()
	mux.HandleFunc("/benefits", func(w http.ResponseWriter, r *http.Request) {
		cookie := r.Header.Get("Cookie")
		acct := r.URL.Query().Get("authuser")
		if strings.Contains(cookie, "sid-nocredit") && acct == "0" {
			fmt.Fprint(w, `<script>window.WIZ_global_data = {"SNlM0e":"tok-1","oPEP7c":"one@example.com"};</script>`)
			return
		}
		if strings.Contains(cookie, "sid-credit") && acct == "0" {
			fmt.Fprint(w, `<script>window.WIZ_global_data = {"SNlM0e":"tok-2","oPEP7c":"two@example.com"};</script>`)
			return
		}
		w.Header().Set("Location", "https://accounts.google.com/")
		w.WriteHeader(http.StatusFound)
	})
	mux.HandleFunc("/_/GoogleDeveloperProfile/data/batchexecute", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Cookie"), "sid-nocredit") {
			fmt.Fprint(w, envelope(`[[[3,1]]]`))
			return
		}
		fmt.Fprint(w, envelope(creditBenefit))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	f := creditFetcher{
		store:  browser.NewStore("default"),
		client: rewriteClient(srv),
	}
	credits, _, _, err := f.fetchAntigravity(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	if credits == nil || credits.Currency != "TRY" || credits.Remaining != 500.25 || credits.Granted != 1200 {
		t.Fatalf("unexpected Google credits: %+v", credits)
	}

	// Malformed envelope fails closed without leaking body contents.
	if _, _, err := parseGoogleDeveloperCredits([]byte("secret-cookie-leak"), now); err == nil || strings.Contains(err.Error(), "secret-cookie-leak") {
		t.Fatalf("expected sanitized parse error, got %v", err)
	}
	// Unapplied credit surfaces a clear error instead of looking empty.
	unappliedHome := setupTestEnv(t)
	writeTestCookies(t, filepath.Join(chromeRoot(unappliedHome), "Default"), now, [][4]string{
		{".google.com", "SID", "/", "sid-unapplied"},
	})
	unappliedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/benefits" && r.URL.Query().Get("authuser") == "0" {
			fmt.Fprint(w, `<script>window.WIZ_global_data = {"SNlM0e":"tok-u","oPEP7c":"u@example.com"};</script>`)
			return
		}
		if r.URL.Path == "/_/GoogleDeveloperProfile/data/batchexecute" {
			fmt.Fprint(w, envelope(`[[[19,2,null,null,null,null,null,null,[1],[null,null,0,2]]]]`))
			return
		}
		w.Header().Set("Location", "https://accounts.google.com/")
		w.WriteHeader(http.StatusFound)
	}))
	defer unappliedSrv.Close()
	uf := creditFetcher{store: browser.NewStore("default"), client: rewriteClient(unappliedSrv)}
	if _, _, _, err := uf.fetchAntigravity(t.Context(), now); err == nil || !strings.Contains(err.Error(), "not applied") {
		t.Fatalf("expected unapplied credit error, got %v", err)
	}
	// Expired unapplied benefit before an active applied benefit must return the applied credit.
	mixed := envelope(`[[[19,2,null,null,null,null,null,null,[1],[null,[1000000000,0],0,2]],[19,2,null,null,null,null,null,null,[1],[null,[1825588800,0],0,2,"",null,[["USD",20],["USD",15],"billingAccounts/Y"]]]]]`)
	if got, wasUnapplied, err := parseGoogleDeveloperCredits([]byte(mixed), now); err != nil || wasUnapplied || got == nil || got.Remaining != 15 {
		t.Fatalf("expected active applied credit after expired unapplied benefit, got %+v unapplied=%v err=%v", got, wasUnapplied, err)
	}

	// Target email from antigravity-oauth-token jumps straight to idx=5 past a signed-out gap at idx=3,
	// beats another account's credit at idx=0, and preserves explicit zero balance when units/nanos are omitted.
	zeroBenefit := `[[[19,2,null,null,null,null,null,null,[1],[null,[1825584578,219316075],0,2,"",null,[["TRY",4983,710000000],["TRY"],"billingAccounts/Z"],null,null,null,null,null,null,null,null,22,[1794048578,219316075]]]]]`
	otherBenefit := `[[[19,2,null,null,null,null,null,null,[1],[null,[1825588800,0],0,2,"",null,[["USD",50],["USD",25],"billingAccounts/O"]]]]]`
	targetHome := setupTestEnv(t)
	cliDir := filepath.Join(targetHome, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(cliDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cliDir, "antigravity-oauth-token"), []byte(`{"id_token_email":"Target@Example.com"}`), 0600); err != nil {
		t.Fatal(err)
	}
	writeTestCookies(t, filepath.Join(chromeRoot(targetHome), "Default"), now, [][4]string{
		{".google.com", "SID", "/", "sid-multi"},
	})
	var probed []string
	listMode := "ok"
	multiMux := http.NewServeMux()
	multiMux.HandleFunc("/ListAccounts", func(w http.ResponseWriter, r *http.Request) {
		switch listMode {
		case "fail":
			w.WriteHeader(http.StatusInternalServerError)
		case "empty":
			fmt.Fprint(w, ")]}'\n"+`["gaia.l.a.r",[]]`)
		case "high":
			fmt.Fprint(w, ")]}'\n"+`["gaia.l.a.r",[["a",0,"","","","",0,0,0,1],["a",0,"","","","",0,0,0,0],["a",0,"","","","",0,0,0,0],["a",0,"","","","",0,0,0,0],["a",0,"","","","",0,0,0,0],["a",0,"","","","",0,0,0,0],["a",0,"","","","",0,0,0,0],["a",0,"","","","",0,0,0,0],["a",0,"","","","",0,0,0,0],["a",0,"","nine@example.com","","",0,0,0,1]]]`)
		default:
			fmt.Fprint(w, ")]}'\n"+`["gaia.l.a.r",[["a",0,"","zero@example.com","","",0,0,0,1],["a",0,"","one@example.com","","",0,0,0,1],["a",0,"","two@example.com","","",0,0,0,1],["a",0,"","gap@example.com","","",0,0,0,0],["a",0,"","four@example.com","","",0,0,0,1],["a",0,"","target@example.com","","",0,0,0,1]]]`)
		}
	})
	multiMux.HandleFunc("/benefits", func(w http.ResponseWriter, r *http.Request) {
		acct := r.URL.Query().Get("authuser")
		probed = append(probed, acct)
		switch acct {
		case "0":
			fmt.Fprint(w, `<script>window.WIZ_global_data = {"SNlM0e":"tok-0","oPEP7c":"zero@example.com"};</script>`)
		case "1", "2", "4":
			fmt.Fprintf(w, `<script>window.WIZ_global_data = {"SNlM0e":"tok-%s","oPEP7c":"user%s@example.com"};</script>`, acct, acct)
		case "3":
			fmt.Fprint(w, `<html>signed out</html>`)
		case "5":
			fmt.Fprint(w, `<script>window.WIZ_global_data = {"SNlM0e":"tok-5","oPEP7c":"target@example.com"};</script>`)
		case "9":
			fmt.Fprint(w, `<script>window.WIZ_global_data = {"SNlM0e":"tok-9","oPEP7c":"nine@example.com"};</script>`)
		default:
			w.Header().Set("Location", "https://accounts.google.com/")
			w.WriteHeader(http.StatusFound)
		}
	})
	multiMux.HandleFunc("/_/GoogleDeveloperProfile/data/batchexecute", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("authuser") {
		case "0":
			if listMode == "high" {
				fmt.Fprint(w, envelope(`[[[3,1]]]`))
			} else {
				fmt.Fprint(w, envelope(otherBenefit))
			}
		case "5":
			fmt.Fprint(w, envelope(zeroBenefit))
		case "9":
			fmt.Fprint(w, envelope(creditBenefit))
		default:
			fmt.Fprint(w, envelope(`[[[3,1]]]`))
		}
	})
	multiSrv := httptest.NewServer(multiMux)
	defer multiSrv.Close()
	mf := creditFetcher{store: browser.NewStore("default"), client: rewriteClient(multiSrv)}
	got, _, _, err := mf.fetchAntigravity(t.Context(), now)
	if err != nil || got == nil || got.Currency != "TRY" || got.Remaining != 0 || got.Granted != 4983.71 {
		t.Fatalf("expected targeted zero TRY credit, got %+v err=%v", got, err)
	}
	if strings.Join(probed, ",") != "5" {
		t.Fatalf("expected only targeted authuser=5 probe, got %v", probed)
	}

	// Fallback without ListAccounts skips signed-out gap at idx=3 and still prefers target email at idx=5.
	probed = nil
	listMode = "fail"
	got, _, _, err = mf.fetchAntigravity(t.Context(), now)
	if err != nil || got == nil || got.Currency != "TRY" || got.Remaining != 0 || got.Granted != 4983.71 {
		t.Fatalf("expected fallback targeted credit across gap, got %+v err=%v", got, err)
	}
	if !slices.Contains(probed, "5") {
		t.Fatalf("expected fallback to reach authuser=5 past gap, got %v", probed)
	}

	// Empty ListAccounts HTTP 200 falls back to probing /benefits instead of treating profile as signed out.
	probed = nil
	listMode = "empty"
	got, _, _, err = mf.fetchAntigravity(t.Context(), now)
	if err != nil || got == nil || got.Granted != 4983.71 || !slices.Contains(probed, "5") {
		t.Fatalf("expected empty ListAccounts fallback to find authuser=5, got %+v probed=%v err=%v", got, probed, err)
	}

	// Mismatched Pass 1 email must not return another account's credit before finding targetEmail.
	mmMux := http.NewServeMux()
	mmMux.HandleFunc("/ListAccounts", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, ")]}'\n"+`["gaia.l.a.r",[["a",0,"","target@example.com","","",0,0,0,1],["a",0,"","alias@example.com","","",0,0,0,1]]]`)
	})
	mmMux.HandleFunc("/benefits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("authuser") == "0" {
			fmt.Fprint(w, `<script>window.WIZ_global_data = {"SNlM0e":"tok-0","oPEP7c":"other@example.com"};</script>`)
			return
		}
		fmt.Fprint(w, `<script>window.WIZ_global_data = {"SNlM0e":"tok-1","oPEP7c":"target@example.com"};</script>`)
	})
	mmMux.HandleFunc("/_/GoogleDeveloperProfile/data/batchexecute", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("authuser") == "0" {
			fmt.Fprint(w, envelope(otherBenefit))
			return
		}
		fmt.Fprint(w, envelope(zeroBenefit))
	})
	mmSrv := httptest.NewServer(mmMux)
	defer mmSrv.Close()
	mmf := creditFetcher{store: browser.NewStore("default"), client: rewriteClient(mmSrv)}
	got, _, _, err = mmf.fetchAntigravity(t.Context(), now)
	if err != nil || got == nil || got.Currency != "TRY" || got.Granted != 4983.71 {
		t.Fatalf("expected mismatched slot 0 not to shadow target on slot 1, got %+v err=%v", got, err)
	}

	// GEMINI_HOME/antigravity-acp unified token file resolves target email, while symlinks are ignored.
	acpHome := t.TempDir()
	acpDir := filepath.Join(acpHome, "antigravity-acp")
	if err := os.MkdirAll(acpDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acpDir, "antigravity-oauth-token-unified-session"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	realTok := filepath.Join(acpDir, "antigravity-oauth-token-unified")
	if err := os.WriteFile(realTok, []byte(`{"id_token_email":"target@example.com"}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GEMINI_HOME", acpHome)
	if got := readAntigravityEmail(); got != "target@example.com" {
		t.Fatalf("expected unified ACP token email, got %q", got)
	}
	symTok := filepath.Join(t.TempDir(), "token-link")
	if err := os.Symlink(realTok, symTok); err == nil && readTokenEmail(symTok) != "" {
		t.Fatal("expected symlink token path to be ignored")
	}

	// Without a local Antigravity token, ListAccounts skips gaps and probes authuser >= 8.
	probed = nil
	listMode = "high"
	t.Setenv("GEMINI_HOME", t.TempDir())
	got, _, _, err = mf.fetchAntigravity(t.Context(), now)
	if err != nil || got == nil || got.Currency != "TRY" || got.Remaining != 500.25 {
		t.Fatalf("expected authuser=9 credit without token, got %+v err=%v", got, err)
	}
	if !slices.Contains(probed, "9") {
		t.Fatalf("expected authuser=9 to be probed, got %v", probed)
	}
}

func TestCreditsCacheAndAccessDenied(t *testing.T) {
	setupTestEnv(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	calls := 0
	fetchOK := func(_ context.Context, _ Provider, at time.Time) (*Credits, string, bool, error) {
		calls++
		return &Credits{Currency: "USD", Remaining: 25, Granted: 50, Expires: "2027-01-01", CheckedAt: at.UTC()}, "2027-01-01", true, nil
	}

	// First call populates cache and second call within 5m hits cache.
	c, r, err := readCreditsWith(t.Context(), "work", Codex, now, false, fetchOK)
	if err != nil || c == nil || c.Remaining != 25 || r != "2027-01-01" || calls != 1 {
		t.Fatalf("unexpected first read: %+v %q %v calls=%d", c, r, err, calls)
	}
	c, r, err = readCreditsWith(t.Context(), "work", Codex, now.Add(4*time.Minute), false, fetchOK)
	if err != nil || c == nil || r != "2027-01-01" || calls != 1 {
		t.Fatalf("expected cache hit: %+v %q %v calls=%d", c, r, err, calls)
	}
	// Force refresh bypasses cache.
	_, _, err = readCreditsWith(t.Context(), "work", Codex, now.Add(4*time.Minute), true, fetchOK)
	if err != nil || calls != 2 {
		t.Fatalf("expected forced refresh: err=%v calls=%d", err, calls)
	}

	// Transient error preserves unexpired cached grant and caches backoff for 1m.
	fetchErr := func(_ context.Context, _ Provider, _ time.Time) (*Credits, string, bool, error) {
		calls++
		return nil, "", false, errors.New("temporary failure")
	}
	c, r, err = readCreditsWith(t.Context(), "work", Codex, now.Add(10*time.Minute), false, fetchErr)
	if err == nil || c == nil || c.Remaining != 25 || r != "2027-01-01" || calls != 3 {
		t.Fatalf("expected cached grant on transient error: %+v %q %v calls=%d", c, r, err, calls)
	}
	_, _, err = readCreditsWith(t.Context(), "work", Codex, now.Add(10*time.Minute+30*time.Second), false, fetchErr)
	if err == nil || calls != 3 {
		t.Fatalf("expected 1m error backoff: err=%v calls=%d", err, calls)
	}

	// Authoritative empty renewal clears stale renewal.json.
	fetchNoRenew := func(_ context.Context, _ Provider, at time.Time) (*Credits, string, bool, error) {
		calls++
		return &Credits{Currency: "USD", Remaining: 25, Granted: 50, Expires: "2027-01-01", CheckedAt: at.UTC()}, "", true, nil
	}
	_, r, err = readCreditsWith(t.Context(), "work", Codex, now.Add(20*time.Minute), true, fetchNoRenew)
	if err != nil || r != "" {
		t.Fatalf("expected stale renewal to be cleared, got %q %v", r, err)
	}

	// Access denial and mid-flight cancellation must never be persisted to meta.json.
	denied := func(_ context.Context, _ Provider, _ time.Time) (*Credits, string, bool, error) {
		calls++
		return nil, "", false, fmt.Errorf("blocked: %w", browser.ErrAccessDenied)
	}
	_, _, err = readCreditsWith(t.Context(), "denied-profile", Claude, now, false, denied)
	if !errors.Is(err, browser.ErrAccessDenied) {
		t.Fatalf("expected ErrAccessDenied, got %v", err)
	}
	dir, err := creditDir("denied-profile", Claude)
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "meta.json")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("access denial should not write meta.json, got %v", statErr)
	}
	canceled := func(_ context.Context, _ Provider, _ time.Time) (*Credits, string, bool, error) {
		return nil, "", false, context.Canceled
	}
	if _, _, err = readCreditsWith(t.Context(), "denied-profile", Claude, now, false, canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "meta.json")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("cancellation should not write meta.json, got %v", statErr)
	}
}

func TestGrantPace(t *testing.T) {
	now := time.Date(2028, 1, 16, 12, 0, 0, 0, time.Local)
	r := Report{Provider: Codex, Credits: &Credits{Issued: "2028-01-01", Expires: "2028-01-31"}}
	if left, ok := r.CreditPaceRemaining(now); !ok || left != 50 {
		t.Fatalf("expected midway through grant, got %v %v", left, ok)
	}
	// Annual Google Developer benefits pace over the active monthly anniversary cycle.
	gNow := time.Date(2026, 12, 22, 22, 49, 38, 0, time.UTC)
	gr := Report{Provider: Antigravity, Credits: &Credits{Issued: "2026-11-07T10:49:38Z", Expires: "2027-11-07T10:49:38Z"}}
	if left, ok := gr.CreditPaceRemaining(gNow); !ok || left != 50 {
		t.Fatalf("expected midway through monthly Google cycle, got %v %v", left, ok)
	}
	// Day-31 anniversary clamps to the end of shorter months.
	clampNow := time.Date(2027, 5, 1, 5, 0, 0, 0, time.UTC)
	clamped := Report{Provider: Antigravity, Credits: &Credits{Issued: "2026-12-31T00:00:00Z", Expires: "2027-12-31T00:00:00Z"}}
	if left, ok := clamped.CreditPaceRemaining(clampNow); !ok || left <= 90 {
		t.Fatalf("expected >90%% left in clamped May cycle, got %v %v", left, ok)
	}
	// Date-only expiry without Issued anchors on the exclusive end day so the last day does not wrap.
	dateOnly := Report{Provider: Antigravity, Credits: &Credits{Expires: "2027-11-20"}}
	lastDay := time.Date(2027, 11, 20, 12, 0, 0, 0, time.Local)
	if left, ok := dateOnly.CreditPaceRemaining(lastDay); !ok || left > 2 {
		t.Fatalf("expected small remaining pace on last valid day, got %v %v", left, ok)
	}
	// Atlantic/Azores March 31 stays day 31 when clampedMonth computes lastDay in UTC.
	if azores, err := time.LoadLocation("Atlantic/Azores"); err == nil {
		base := time.Date(2030, 1, 31, 12, 0, 0, 0, azores)
		if got := clampedMonth(base, 2); got.Day() != 31 {
			t.Fatalf("expected March 31 in Atlantic/Azores, got %v", got)
		}
	}
	// Short Antigravity grants (<= 45d) use [Issued, Expires] directly.
	short := Report{Provider: Antigravity, Credits: &Credits{Issued: "2028-01-01", Expires: "2028-01-31"}}
	if left, ok := short.CreditPaceRemaining(now); !ok || left != 50 {
		t.Fatalf("expected 50%% for short Antigravity grant, got %v %v", left, ok)
	}
	// Expired and undated Antigravity grants return false.
	expired := Report{Provider: Antigravity, Credits: &Credits{Issued: "2025-11-07T10:49:38Z", Expires: "2026-11-07T10:49:38Z"}}
	if _, ok := expired.CreditPaceRemaining(gNow); ok {
		t.Fatal("expired grant should have no pace")
	}
	undated := Report{Provider: Antigravity, Credits: &Credits{Currency: "USD", Remaining: 10, Granted: 20}}
	if _, ok := undated.CreditPaceRemaining(gNow); ok {
		t.Fatal("undated grant should have no pace")
	}
}

func TestAntigravityRenewal(t *testing.T) {
	live := &Credits{Currency: "TRY", Remaining: 0, Granted: 4983.71, Issued: "2026-11-07T10:49:38Z", Expires: "2027-11-07T10:49:38Z"}
	got := antigravityRenewal(live, time.Date(2026, 12, 30, 1, 51, 0, 0, time.UTC))
	if got != "2027-01-07T10:49:38Z" {
		t.Fatalf("expected 2027-01-07T10:49:38Z, got %q", got)
	}
	if disp := (Report{Renews: got}).DisplayRenewal(); disp != "2027-01-07" {
		t.Fatalf("expected display renewal 2027-01-07, got %q", disp)
	}

	// Exact monthly boundary rollover.
	if r := antigravityRenewal(live, time.Date(2027, 1, 7, 10, 49, 37, 0, time.UTC)); r != "2027-01-07T10:49:38Z" {
		t.Fatalf("expected 2027-01-07T10:49:38Z before boundary, got %q", r)
	}
	if r := antigravityRenewal(live, time.Date(2027, 1, 7, 10, 49, 38, 0, time.UTC)); r != "2027-02-07T10:49:38Z" {
		t.Fatalf("expected 2027-02-07T10:49:38Z at boundary, got %q", r)
	}

	// Month-12 exact anniversary matches Expires without capping.
	if r := antigravityRenewal(live, time.Date(2027, 10, 20, 12, 0, 0, 0, time.UTC)); r != "2027-11-07T10:49:38Z" {
		t.Fatalf("expected 2027-11-07T10:49:38Z in month 12, got %q", r)
	}

	// Day-31 clamping in February and recovery in March.
	day31 := &Credits{Issued: "2026-12-31T00:00:00Z", Expires: "2027-12-31T00:00:00Z"}
	if r := antigravityRenewal(day31, time.Date(2027, 2, 15, 12, 0, 0, 0, time.UTC)); r != "2027-02-28T00:00:00Z" {
		t.Fatalf("expected clamped Feb renewal 2027-02-28T00:00:00Z, got %q", r)
	}
	if r := antigravityRenewal(day31, time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)); r != "2027-03-31T00:00:00Z" {
		t.Fatalf("expected March renewal 2027-03-31T00:00:00Z, got %q", r)
	}

	// Date-only Expires without Issued anchors on the exclusive end day.
	dateOnly := &Credits{Expires: "2027-11-20"}
	if r := antigravityRenewal(dateOnly, time.Date(2027, 1, 10, 12, 0, 0, 0, time.Local)); r != "2027-01-21" {
		t.Fatalf("expected 2027-01-21 in Jan, got %q", r)
	}
	if r := antigravityRenewal(dateOnly, time.Date(2027, 11, 20, 12, 0, 0, 0, time.Local)); r != "2027-11-21" {
		t.Fatalf("expected 2027-11-21 on last valid day, got %q", r)
	}

	// Early non-anniversary expiry suppresses renewal while pacing to the capped expiry.
	capped := &Credits{Issued: "2026-11-07T10:49:38Z", Expires: "2027-10-20T10:49:38Z"}
	cappedNow := time.Date(2027, 10, 15, 12, 0, 0, 0, time.UTC)
	if r := antigravityRenewal(capped, cappedNow); r != "" {
		t.Fatalf("expected empty renewal when capped by expiry, got %q", r)
	}
	if pace, ok := (Report{Provider: Antigravity, Credits: capped}).CreditPaceRemaining(cappedNow); !ok || pace <= 0 || pace >= 50 {
		t.Fatalf("expected pace strictly between 0 and 50, got %v %v", pace, ok)
	}

	// Final valid day of a date-only annual grant suppresses renewal and paces across that day.
	annualDateOnly := &Credits{Issued: "2026-11-07", Expires: "2027-11-07"}
	finalDay := time.Date(2027, 11, 7, 12, 0, 0, 0, time.Local)
	if r := antigravityRenewal(annualDateOnly, finalDay); r != "" {
		t.Fatalf("expected empty renewal on final valid day, got %q", r)
	}
	if pace, ok := (Report{Provider: Antigravity, Credits: annualDateOnly}).CreditPaceRemaining(finalDay); !ok || pace != 50 {
		t.Fatalf("expected 50%% pace on final valid day, got %v %v", pace, ok)
	}

	// Short (<= 45d) grant uses its exclusive expiry date.
	short := &Credits{Issued: "2028-01-01", Expires: "2028-01-31"}
	if r := antigravityRenewal(short, time.Date(2028, 1, 16, 12, 0, 0, 0, time.Local)); r != "2028-02-01" {
		t.Fatalf("expected 2028-02-01 for short grant, got %q", r)
	}

	// Expired, future, undated, and malformed grants return empty renewal.
	for _, c := range []*Credits{
		nil,
		{Issued: "2025-11-07T10:49:38Z", Expires: "2026-11-07T10:49:38Z"},
		{Issued: "2027-01-01T00:00:00Z", Expires: "2028-01-01T00:00:00Z"},
		{Currency: "TRY", Remaining: 10, Granted: 20},
		{Issued: "bad-date", Expires: "2027-11-07T10:49:38Z"},
	} {
		if r := antigravityRenewal(c, time.Date(2026, 12, 30, 1, 51, 0, 0, time.UTC)); r != "" {
			t.Fatalf("expected empty renewal for %+v, got %q", c, r)
		}
	}

	// Cache behavior for Antigravity: upgrade without renewal.json, monthly rollover, and transient error.
	setupTestEnv(t)
	dir, err := creditDir("ag-cache", Antigravity)
	if err != nil {
		t.Fatal(err)
	}
	cachedGrant := &Credits{
		Currency:  "TRY",
		Remaining: 0,
		Granted:   4983.71,
		Issued:    "2026-11-07T10:49:38Z",
		Expires:   "2027-11-07T10:49:38Z",
		CheckedAt: time.Date(2026, 12, 30, 1, 50, 0, 0, time.UTC),
	}
	if err := writeJSON(dir, "grant.json", cachedGrant); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dir, "meta.json", syncMeta{CheckedAt: cachedGrant.CheckedAt, OK: true}); err != nil {
		t.Fatal(err)
	}
	noCall := func(context.Context, Provider, time.Time) (*Credits, string, bool, error) {
		t.Fatal("unexpected fetch on warm cache")
		return nil, "", false, nil
	}
	c, r, err := readCreditsWith(t.Context(), "ag-cache", Antigravity, time.Date(2026, 12, 30, 1, 51, 0, 0, time.UTC), false, noCall)
	if err != nil || c == nil || r != "2027-01-07T10:49:38Z" {
		t.Fatalf("expected warm-cache upgrade renewal 2027-01-07T10:49:38Z, got %+v %q %v", c, r, err)
	}

	rolloverChecked := time.Date(2027, 1, 7, 10, 48, 0, 0, time.UTC)
	if err := writeJSON(dir, "meta.json", syncMeta{CheckedAt: rolloverChecked, OK: true}); err != nil {
		t.Fatal(err)
	}
	c, r, err = readCreditsWith(t.Context(), "ag-cache", Antigravity, time.Date(2027, 1, 7, 10, 50, 0, 0, time.UTC), false, noCall)
	if err != nil || c == nil || r != "2027-02-07T10:49:38Z" {
		t.Fatalf("expected warm-cache rollover renewal 2027-02-07T10:49:38Z, got %+v %q %v", c, r, err)
	}

	fetchErr := func(context.Context, Provider, time.Time) (*Credits, string, bool, error) {
		return nil, "", false, errors.New("temporary failure")
	}
	c, r, err = readCreditsWith(t.Context(), "ag-cache", Antigravity, time.Date(2027, 1, 8, 12, 0, 0, 0, time.UTC), false, fetchErr)
	if err == nil || c == nil || r != "2027-02-07T10:49:38Z" {
		t.Fatalf("expected active renewal on transient error, got %+v %q %v", c, r, err)
	}

	fetchOK := func(_ context.Context, _ Provider, at time.Time) (*Credits, string, bool, error) {
		fresh := *cachedGrant
		fresh.CheckedAt = at.UTC()
		return &fresh, "", false, nil
	}
	c, r, err = readCreditsWith(t.Context(), "ag-cache", Antigravity, time.Date(2027, 1, 8, 12, 0, 0, 0, time.UTC), true, fetchOK)
	if err != nil || c == nil || r != "2027-02-07T10:49:38Z" {
		t.Fatalf("expected derived renewal on fresh fetch, got %+v %q %v", c, r, err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "renewal.json")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Antigravity should not write renewal.json, got %v", statErr)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func rewriteClient(srv *httptest.Server) *http.Client {
	return &http.Client{
		CheckRedirect: defaultHTTPClient.CheckRedirect,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			clone.URL.Scheme = "http"
			clone.URL.Host = strings.TrimPrefix(srv.URL, "http://")
			return srv.Client().Transport.RoundTrip(clone)
		}),
	}
}
