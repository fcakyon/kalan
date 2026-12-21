package kalan

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fcakyon/kalan/internal/browser"
)

const (
	maxJSONBytes        = 2 << 20
	maxHTMLBytes        = 4 << 20
	maxUnixTimestamp    = 253402300799 // 9999-12-31T23:59:59Z
	openaiStorageOrigin = "https://platform.openai.com"
	openaiAPI           = "https://api.openai.com"
	chatgptBase         = "https://chatgpt.com"
	claudePlatformBase  = "https://platform.claude.com"
	claudeWebBase       = "https://claude.ai"
	googleBase          = "https://me.developers.google.com"
	googleAccountsBase  = "https://accounts.google.com"
)

var (
	errGoogleCreditUnapplied = errors.New("Google Developer credit is not applied to a billing account")
	orgUUIDPattern           = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	wizTokenPattern          = regexp.MustCompile(`"SNlM0e":("(?:[^"\\]|\\.)*")`)
	wizEmailPattern          = regexp.MustCompile(`"oPEP7c":("(?:[^"\\]|\\.)*")`)
	defaultHTTPClient        = &http.Client{
		Timeout: 4 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
)

type creditFetcher struct {
	store  *browser.Store
	client *http.Client
}

func newDefaultFetcher(profile string) creditFetcher {
	return creditFetcher{
		store:  browser.NewStore(profile),
		client: defaultHTTPClient,
	}
}

type grantItem struct {
	currency  string
	remaining float64
	granted   float64
	issued    string
	expires   string
}

func summarizeGrants(items []grantItem, now time.Time) *Credits {
	var (
		hasLatest bool
		latest    grantItem
		hasAvail  bool
		currency  string
		issued    string
		sameIssue bool
		remCents  float64
		grCents   float64
		soonest   string
		soonTime  time.Time
	)
	for _, item := range items {
		if !currencyCode.MatchString(item.currency) || !finite(item.granted) || item.granted <= 0 {
			continue
		}
		var end time.Time
		if item.expires != "" {
			var err error
			end, err = (Credits{Expires: item.expires}).expiration()
			if err != nil || !now.Before(end) {
				continue
			}
		}
		item.remaining = max(0, min(item.remaining, item.granted))
		if item.remaining == 0 {
			if !hasLatest || item.issued > latest.issued {
				latest = item
				hasLatest = true
			}
			continue
		}
		if !hasAvail {
			hasAvail = true
			currency = item.currency
			issued = item.issued
			sameIssue = issued != ""
		} else if item.currency != currency {
			return nil
		} else if item.issued != issued {
			sameIssue = false
		}
		remCents += item.remaining * 100
		grCents += item.granted * 100
		if !end.IsZero() && (soonest == "" || end.Before(soonTime)) {
			soonest = item.expires
			soonTime = end
		}
	}
	if !hasAvail {
		if !hasLatest || math.Round(latest.granted*100) <= 0 {
			return nil
		}
		return &Credits{Currency: latest.currency, Remaining: 0, Granted: math.Round(latest.granted*100) / 100, Issued: latest.issued, Expires: latest.expires, CheckedAt: now.UTC()}
	}
	roundedGranted := math.Round(grCents)
	if roundedGranted <= 0 {
		return nil
	}
	res := &Credits{
		Currency:  currency,
		Remaining: math.Round(remCents) / 100,
		Granted:   roundedGranted / 100,
		Expires:   soonest,
		CheckedAt: now.UTC(),
	}
	if sameIssue {
		res.Issued = issued
	}
	return res
}

func (f creditFetcher) fetch(ctx context.Context, provider Provider, now time.Time) (*Credits, string, bool, error) {
	switch provider {
	case Codex:
		return f.fetchCodex(ctx, now)
	case Claude:
		return f.fetchClaude(ctx, now)
	case Antigravity:
		return f.fetchAntigravity(ctx, now)
	default:
		return nil, "", false, errors.New("unknown provider")
	}
}

func fetchWithRenewal(
	ctx context.Context,
	now time.Time,
	grantsFn func(context.Context, time.Time) (*Credits, error),
	renewalFn func(context.Context, time.Time) (string, bool),
) (*Credits, string, bool, error) {
	var (
		credits   *Credits
		creditEr  error
		renewal   string
		renewalOK bool
		wg        sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		credits, creditEr = grantsFn(ctx, now)
	}()
	go func() {
		defer wg.Done()
		rCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		renewal, renewalOK = renewalFn(rCtx, now)
	}()
	wg.Wait()
	return credits, renewal, renewalOK, creditEr
}

func (f creditFetcher) doRequest(req *http.Request, limit int64) (int, []byte, error) {
	req.Header.Set("User-Agent", "kalan/"+Version)
	resp, err := f.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

func (f creditFetcher) doGET(ctx context.Context, rawURL, cookieHeader, accept string, limit int64, extra map[string]string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, err
	}
	if cookieHeader != "" {
		req.Header.Set("Cookie", cookieHeader)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	return f.doRequest(req, limit)
}

func sessionOutcome(ctx context.Context, service, signInURL string, signedIn, rejected bool, accessErr error) error {
	if signedIn {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if accessErr != nil {
		return accessErr
	}
	if rejected {
		return fmt.Errorf("%s session expired; open %s in your browser", service, signInURL)
	}
	return fmt.Errorf("no %s session found; sign in at %s", service, signInURL)
}

func headerHasCookie(header, name string) bool {
	prefix := name + "="
	for _, part := range strings.Split(header, "; ") {
		if strings.HasPrefix(part, prefix) && len(part) > len(prefix) {
			return true
		}
	}
	return false
}

func (f creditFetcher) fetchCodex(ctx context.Context, now time.Time) (*Credits, string, bool, error) {
	return fetchWithRenewal(ctx, now, f.fetchOpenAIGrants, f.fetchOpenAIRenewal)
}

func (f creditFetcher) fetchOpenAIGrants(ctx context.Context, now time.Time) (*Credits, error) {
	entries, accessErr := f.store.LocalStorage(ctx, openaiStorageOrigin, "oai-auth:onboard")
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	seen := make(map[string]bool)
	var signedIn, rejected bool
	for _, entry := range entries {
		var auth struct {
			AccessToken string `json:"accessToken"`
		}
		if json.Unmarshal([]byte(entry.Value), &auth) != nil || !safeHeaderToken(auth.AccessToken) || seen[auth.AccessToken] {
			continue
		}
		seen[auth.AccessToken] = true
		if exp, ok := jwtExpiry(auth.AccessToken); ok && exp <= now.Unix() {
			rejected = true
			continue
		}
		sessionKey, status, err := f.exchangeOpenAISession(ctx, auth.AccessToken)
		if err != nil {
			return nil, err
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			rejected = true
			continue
		}
		grants, status, err := f.readOpenAIGrants(ctx, sessionKey, now)
		if err != nil {
			return nil, err
		}
		if status == http.StatusUnauthorized {
			rejected = true
			continue
		}
		signedIn = true
		if credits := summarizeGrants(grants, now); credits != nil {
			return credits, nil
		}
	}
	return nil, sessionOutcome(ctx, "OpenAI platform", "platform.openai.com", signedIn, rejected, accessErr)
}

func jwtExpiry(token string) (int64, bool) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return 0, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0, false
	}
	var payload struct {
		Exp *float64 `json:"exp"`
	}
	if json.Unmarshal(raw, &payload) != nil || payload.Exp == nil || !validUnixFloat(*payload.Exp) {
		return 0, false
	}
	return int64(*payload.Exp), true
}

func (f creditFetcher) exchangeOpenAISession(ctx context.Context, accessToken string) (string, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, openaiAPI+"/v1/dashboard/onboarding/login", bytes.NewReader([]byte(`{"app":"api"}`)))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	status, body, err := f.doRequest(req, maxJSONBytes)
	if err != nil {
		if ctx.Err() != nil {
			return "", 0, ctx.Err()
		}
		return "", 0, errors.New("OpenAI session exchange failed")
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return "", status, nil
	}
	if status != http.StatusOK {
		return "", status, statusError("OpenAI platform", status)
	}
	var reply struct {
		User struct {
			Session struct {
				SensitiveID string `json:"sensitive_id"`
			} `json:"session"`
		} `json:"user"`
	}
	if json.Unmarshal(body, &reply) != nil || !safeHeaderToken(reply.User.Session.SensitiveID) {
		return "", status, errors.New("OpenAI session response invalid")
	}
	return reply.User.Session.SensitiveID, status, nil
}

func (f creditFetcher) readOpenAIGrants(ctx context.Context, sessionKey string, now time.Time) ([]grantItem, int, error) {
	status, body, err := f.doGET(ctx, openaiAPI+"/v1/dashboard/billing/credit_grants", "", "application/json", maxJSONBytes, map[string]string{
		"Authorization": "Bearer " + sessionKey,
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, errors.New("OpenAI credit grants request failed")
	}
	if status == http.StatusUnauthorized {
		return nil, status, nil
	}
	if status != http.StatusOK {
		return nil, status, statusError("OpenAI platform", status)
	}
	var payload struct {
		Grants *struct {
			Data []struct {
				ID          string   `json:"id"`
				GrantAmount *float64 `json:"grant_amount"`
				UsedAmount  *float64 `json:"used_amount"`
				EffectiveAt *float64 `json:"effective_at"`
				ExpiresAt   *float64 `json:"expires_at"`
				IsScheduled bool     `json:"is_scheduled"`
			} `json:"data"`
		} `json:"grants"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return nil, status, errors.New("OpenAI credit grants response invalid")
	}
	if payload.Grants == nil {
		return nil, status, nil
	}
	nowSec := float64(now.Unix())
	var items []grantItem
	for _, g := range payload.Grants.Data {
		if !strings.HasPrefix(g.ID, "chatgpt_api_credits_promo_") || g.IsScheduled {
			continue
		}
		if g.GrantAmount == nil || !finite(*g.GrantAmount) || *g.GrantAmount <= 0 {
			continue
		}
		if g.EffectiveAt != nil && validUnixFloat(*g.EffectiveAt) && *g.EffectiveAt > nowSec {
			continue
		}
		if g.ExpiresAt != nil && *g.ExpiresAt > 0 {
			if !validUnixFloat(*g.ExpiresAt) || *g.ExpiresAt <= nowSec {
				continue
			}
		}
		used := 0.0
		if g.UsedAmount != nil && finite(*g.UsedAmount) {
			used = max(0, min(*g.UsedAmount, *g.GrantAmount))
		}
		var issued, expires string
		if g.EffectiveAt != nil && validUnixFloat(*g.EffectiveAt) {
			issued = time.Unix(int64(*g.EffectiveAt), 0).UTC().Format(time.RFC3339)
		}
		if g.ExpiresAt != nil && validUnixFloat(*g.ExpiresAt) {
			expires = time.Unix(int64(*g.ExpiresAt), 0).UTC().Format(time.RFC3339)
		}
		items = append(items, grantItem{
			currency:  "USD",
			remaining: *g.GrantAmount - used,
			granted:   *g.GrantAmount,
			issued:    issued,
			expires:   expires,
		})
	}
	return items, status, nil
}

func (f creditFetcher) fetchOpenAIRenewal(ctx context.Context, now time.Time) (string, bool) {
	profiles, _ := f.store.CookieProfiles(ctx, []string{"chatgpt.com"}, nil)
	subURL := chatgptBase + "/backend-api/subscriptions"
	var sawAuth, sawError bool
	for _, p := range profiles {
		cookieHeader := browser.Header(p.Cookies, subURL, now)
		if cookieHeader == "" {
			continue
		}
		status, body, err := f.doGET(ctx, subURL, cookieHeader, "application/json", maxJSONBytes, map[string]string{
			"Accept-Language": "en-US,en;q=0.9",
		})
		if err != nil || status == http.StatusTooManyRequests || status >= 500 {
			sawError = true
			continue
		}
		if status == http.StatusUnauthorized {
			status, body, err = f.retryChatGPTSession(ctx, p.Cookies, subURL, now)
			if err != nil || status == http.StatusTooManyRequests || status >= 500 {
				sawError = true
				continue
			}
		}
		if status == http.StatusOK {
			if day, ok := parseOpenAIRenewal(body, now); ok {
				if day != "" {
					return day, true
				}
				sawAuth = true
			} else {
				sawError = true
			}
		}
	}
	return "", sawAuth && !sawError && ctx.Err() == nil
}

func (f creditFetcher) retryChatGPTSession(ctx context.Context, cookies []browser.Cookie, subURL string, now time.Time) (int, []byte, error) {
	sessionURL := chatgptBase + "/api/auth/session"
	sessHeader := browser.Header(cookies, sessionURL, now)
	if sessHeader == "" {
		return http.StatusUnauthorized, nil, nil
	}
	sStatus, sBody, err := f.doGET(ctx, sessionURL, sessHeader, "application/json", maxJSONBytes, nil)
	if err != nil {
		return 0, nil, err
	}
	if sStatus == http.StatusUnauthorized || sStatus == http.StatusForbidden {
		return sStatus, nil, nil
	}
	if sStatus != http.StatusOK {
		return sStatus, nil, errors.New("session request failed")
	}
	var sess struct {
		AccessToken string `json:"accessToken"`
		Account     struct {
			ID string `json:"id"`
		} `json:"account"`
	}
	if json.Unmarshal(sBody, &sess) != nil {
		return 0, nil, errors.New("invalid session payload")
	}
	if !safeHeaderToken(sess.AccessToken) || !orgUUIDPattern.MatchString(sess.Account.ID) {
		return http.StatusUnauthorized, nil, nil
	}
	retryURL := subURL + "?account_id=" + url.QueryEscape(sess.Account.ID)
	return f.doGET(ctx, retryURL, browser.Header(cookies, retryURL, now), "application/json", maxJSONBytes, map[string]string{
		"Authorization":      "Bearer " + sess.AccessToken,
		"ChatGPT-Account-Id": sess.Account.ID,
		"Accept-Language":    "en-US,en;q=0.9",
	})
}

func parseOpenAIRenewal(body []byte, now time.Time) (string, bool) {
	var raw map[string]any
	if json.Unmarshal(body, &raw) != nil {
		return "", false
	}
	willRenew, ok := raw["will_renew"].(bool)
	if !ok {
		willRenew, ok = raw["willRenew"].(bool)
	}
	if !ok {
		return "", false
	}
	if !willRenew {
		return "", true
	}
	activeUntil, _ := raw["active_until"].(string)
	if activeUntil == "" {
		activeUntil, _ = raw["activeUntil"].(string)
	}
	return futureDateOnly(activeUntil, now), true
}

func (f creditFetcher) fetchClaude(ctx context.Context, now time.Time) (*Credits, string, bool, error) {
	profiles, accessErr := f.store.CookieProfiles(ctx, []string{"platform.claude.com", "claude.com", "claude.ai"}, []string{"sessionKey"})
	if ctx.Err() != nil {
		return nil, "", false, ctx.Err()
	}
	return fetchWithRenewal(ctx, now,
		func(c context.Context, at time.Time) (*Credits, error) {
			return f.fetchClaudeGrants(c, profiles, accessErr, at)
		},
		func(c context.Context, at time.Time) (string, bool) {
			return f.fetchClaudeRenewal(c, profiles, at)
		},
	)
}

func (f creditFetcher) fetchClaudeGrants(ctx context.Context, profiles []browser.CookieProfile, accessErr error, now time.Time) (*Credits, error) {
	orgsURL := claudePlatformBase + "/api/organizations"
	var signedIn, rejected bool
	for _, p := range profiles {
		cookieHeader := browser.Header(p.Cookies, orgsURL, now)
		if !headerHasCookie(cookieHeader, "sessionKey") {
			continue
		}
		status, body, err := f.doGET(ctx, orgsURL, cookieHeader, "application/json", maxJSONBytes, nil)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("Claude Console request failed")
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			rejected = true
			continue
		}
		if status != http.StatusOK {
			return nil, statusError("Claude Console", status)
		}
		var orgs []struct {
			UUID         string   `json:"uuid"`
			Capabilities []string `json:"capabilities"`
		}
		if json.Unmarshal(body, &orgs) != nil {
			return nil, errors.New("Claude Console organizations response invalid")
		}
		for _, org := range orgs {
			if !slices.Contains(org.Capabilities, "api") || !orgUUIDPattern.MatchString(org.UUID) {
				continue
			}
			creditsURL := fmt.Sprintf("%s/api/organizations/%s/prepaid/credits", claudePlatformBase, org.UUID)
			cStatus, cBody, err := f.doGET(ctx, creditsURL, browser.Header(p.Cookies, creditsURL, now), "application/json", maxJSONBytes, nil)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, errors.New("Claude Console credits request failed")
			}
			if cStatus == http.StatusUnauthorized {
				rejected = true
				break
			}
			signedIn = true
			if cStatus == http.StatusForbidden {
				continue
			}
			if cStatus != http.StatusOK {
				return nil, statusError("Claude Console", cStatus)
			}
			items, err := parseClaudeCredits(cBody, now)
			if err != nil {
				return nil, err
			}
			if credits := summarizeGrants(items, now); credits != nil {
				return credits, nil
			}
		}
	}
	return nil, sessionOutcome(ctx, "Claude Console", "platform.claude.com", signedIn, rejected, accessErr)
}

func parseClaudeCredits(body []byte, now time.Time) ([]grantItem, error) {
	var raw struct {
		Currency string `json:"currency"`
		Balance  *struct {
			Credits *struct {
				Exponent *int `json:"exponent"`
			} `json:"credits"`
		} `json:"balance"`
		PromoTranches []struct {
			ProgramID string      `json:"program_id"`
			Granted   json.Number `json:"granted_amount_minor_units"`
			Remaining json.Number `json:"remaining_amount_minor_units"`
			GrantedAt string      `json:"granted_at"`
			ExpiresAt string      `json:"expires_at"`
		} `json:"promo_tranches"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return nil, errors.New("Claude Console credits response invalid")
	}
	currency := strings.TrimSpace(raw.Currency)
	if currency == "" {
		currency = "USD"
	}
	if !currencyCode.MatchString(currency) {
		return nil, errors.New("Claude Console currency invalid")
	}
	exponent := 2
	if raw.Balance != nil && raw.Balance.Credits != nil && raw.Balance.Credits.Exponent != nil {
		exponent = *raw.Balance.Credits.Exponent
		if exponent < 0 || exponent > 4 {
			return nil, errors.New("Claude Console currency exponent invalid")
		}
	}
	scale := math.Pow10(exponent)
	var items []grantItem
	for _, t := range raw.PromoTranches {
		if t.ProgramID != "subscription_api_credit" {
			continue
		}
		grantedMinor, err := t.Granted.Int64()
		if err != nil || grantedMinor <= 0 {
			continue
		}
		remMinor, err := t.Remaining.Int64()
		if err != nil {
			continue
		}
		var expires string
		if t.ExpiresAt != "" {
			end, err := (Credits{Expires: t.ExpiresAt}).expiration()
			if err != nil || !now.Before(end) {
				continue
			}
			if len(t.ExpiresAt) == len(time.DateOnly) {
				expires = t.ExpiresAt
			} else {
				expires = end.UTC().Format(time.RFC3339)
			}
		}
		var issued string
		if t.GrantedAt != "" {
			if parsed, err := time.Parse(time.RFC3339, t.GrantedAt); err == nil {
				issued = parsed.UTC().Format(time.RFC3339)
			}
		}
		items = append(items, grantItem{
			currency:  currency,
			remaining: max(0, float64(remMinor)) / scale,
			granted:   float64(grantedMinor) / scale,
			issued:    issued,
			expires:   expires,
		})
	}
	return items, nil
}

func (f creditFetcher) fetchClaudeRenewal(ctx context.Context, profiles []browser.CookieProfile, now time.Time) (string, bool) {
	accountURL := claudeWebBase + "/api/account"
	var sawAuth, sawError bool
	for _, p := range profiles {
		cookieHeader := browser.Header(p.Cookies, accountURL, now)
		if !headerHasCookie(cookieHeader, "sessionKey") {
			continue
		}
		status, body, err := f.doGET(ctx, accountURL, cookieHeader, "application/json", maxJSONBytes, nil)
		if err != nil || status == http.StatusTooManyRequests || status >= 500 {
			sawError = true
			continue
		}
		if status != http.StatusOK {
			continue
		}
		var account struct {
			Memberships []struct {
				Organization struct {
					UUID         string   `json:"uuid"`
					Capabilities []string `json:"capabilities"`
				} `json:"organization"`
			} `json:"memberships"`
		}
		if json.Unmarshal(body, &account) != nil {
			sawError = true
			continue
		}
		var chatOrgs, otherOrgs []string
		for _, m := range account.Memberships {
			if !orgUUIDPattern.MatchString(m.Organization.UUID) {
				continue
			}
			if slices.Contains(m.Organization.Capabilities, "chat") {
				chatOrgs = append(chatOrgs, m.Organization.UUID)
			} else {
				otherOrgs = append(otherOrgs, m.Organization.UUID)
			}
		}
		for _, orgID := range append(chatOrgs, otherOrgs...) {
			subURL := fmt.Sprintf("%s/api/organizations/%s/subscription_details", claudeWebBase, orgID)
			sStatus, sBody, err := f.doGET(ctx, subURL, browser.Header(p.Cookies, subURL, now), "application/json", maxJSONBytes, nil)
			if err != nil || sStatus == http.StatusTooManyRequests || sStatus >= 500 {
				sawError = true
				continue
			}
			if sStatus != http.StatusOK {
				continue
			}
			if day, ok := parseClaudeRenewal(sBody, now); ok {
				if day != "" {
					return day, true
				}
				sawAuth = true
			} else {
				sawError = true
			}
		}
	}
	return "", sawAuth && !sawError && ctx.Err() == nil
}

func parseClaudeRenewal(body []byte, now time.Time) (string, bool) {
	var raw struct {
		Status           string  `json:"status"`
		NextChargeAt     *string `json:"next_charge_at"`
		NextChargeDate   *string `json:"next_charge_date"`
		PlanEndingAt     *string `json:"plan_ending_at"`
		PlanEndingBefore *string `json:"plan_ending_before"`
	}
	if json.Unmarshal(body, &raw) != nil || raw.Status == "" {
		return "", false
	}
	if raw.Status != "active" && raw.Status != "trialing" {
		return "", true
	}
	if (raw.PlanEndingAt != nil && *raw.PlanEndingAt != "") || (raw.PlanEndingBefore != nil && *raw.PlanEndingBefore != "") {
		return "", true
	}
	for _, ptr := range []*string{raw.NextChargeAt, raw.NextChargeDate} {
		if ptr != nil && *ptr != "" {
			if day := futureDateOnly(*ptr, now); day != "" {
				return day, true
			}
		}
	}
	return "", true
}

type googleAccount struct {
	index int
	email string
}

type googleProbeResult struct {
	email     string
	credits   *Credits
	unapplied bool
}

func readAntigravityEmail() string {
	dir := strings.TrimSpace(os.Getenv("GEMINI_HOME"))
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		dir = filepath.Join(home, ".gemini")
	}
	unified := strings.ToLower(strings.TrimSpace(os.Getenv("AGY_UNIFIED_LOGIN")))
	allowUnified := unified == "" || unified == "1" || unified == "true" || unified == "on"
	for _, sub := range []string{"antigravity-cli", "antigravity-acp"} {
		cliDir := filepath.Join(dir, sub)
		tokenFile := "antigravity-oauth-token"
		if allowUnified {
			if info, err := os.Lstat(filepath.Join(cliDir, tokenFile+"-unified-session")); err == nil && info.Mode().IsRegular() {
				tokenFile += "-unified"
			}
		}
		if email := readTokenEmail(filepath.Join(cliDir, tokenFile)); email != "" {
			return email
		}
	}
	return ""
}

func readTokenEmail(path string) string {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(file, 64<<10))
	if err != nil {
		return ""
	}
	var tok struct {
		IDTokenEmail string `json:"id_token_email"`
	}
	if json.Unmarshal(raw, &tok) != nil {
		return ""
	}
	email := strings.ToLower(strings.TrimSpace(tok.IDTokenEmail))
	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" || domain == "" || strings.Contains(domain, "@") || !strings.Contains(domain, ".") || strings.ContainsAny(email, " \t\r\n") {
		return ""
	}
	return email
}

func (f creditFetcher) listGoogleAccounts(ctx context.Context, cookies []browser.Cookie, now time.Time) ([]googleAccount, error) {
	listURL := googleAccountsBase + "/ListAccounts?gpsia=1&source=ChromiumBrowser&json=standard"
	hdr := browser.Header(cookies, listURL, now)
	if hdr == "" {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, listURL, strings.NewReader(" "))
	if err != nil {
		return nil, nil
	}
	req.Header.Set("Cookie", hdr)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	status, body, err := f.doRequest(req, maxJSONBytes)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, nil
	}
	trimmed := bytes.TrimPrefix(bytes.TrimSpace(body), []byte(")]}'"))
	var outer []any
	if json.Unmarshal(trimmed, &outer) != nil || len(outer) < 2 {
		return nil, nil
	}
	entries, ok := outer[1].([]any)
	if !ok {
		return nil, nil
	}
	accounts := make([]googleAccount, 0, len(entries))
	for i, raw := range entries {
		entry, ok := raw.([]any)
		if !ok || len(entry) <= 9 || entry[9] != float64(1) {
			continue
		}
		email := ""
		if s, ok := entry[3].(string); ok {
			email = strings.ToLower(strings.TrimSpace(s))
		}
		accounts = append(accounts, googleAccount{index: i, email: email})
	}
	return accounts, nil
}

func checkGoogleStatus(ctx context.Context, status int, err error) (bool, error) {
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, errors.New("Google Developer Program request failed")
	}
	if isGoogleDenied(status) {
		return false, nil
	}
	if status != http.StatusOK {
		return false, statusError("Google Developer Program", status)
	}
	return true, nil
}

func (f creditFetcher) probeGoogleAccount(
	ctx context.Context,
	cookies []browser.Cookie,
	pageCookies string,
	account int,
	seenEmails map[string]bool,
	onlyEmail string,
	now time.Time,
) (googleProbeResult, bool, error) {
	pageURL := googleBase + "/benefits?authuser=" + strconv.Itoa(account)
	status, pageBody, err := f.doGET(ctx, pageURL, pageCookies, "text/html", maxHTMLBytes, nil)
	if ok, err := checkGoogleStatus(ctx, status, err); !ok {
		return googleProbeResult{}, false, err
	}
	token := wizValue(pageBody, wizTokenPattern)
	if token == "" {
		return googleProbeResult{}, false, nil
	}
	email := strings.ToLower(wizValue(pageBody, wizEmailPattern))
	if email == "" || seenEmails[email] {
		return googleProbeResult{}, false, nil
	}
	if onlyEmail != "" && email != onlyEmail {
		return googleProbeResult{email: email}, true, nil
	}

	rpcURL := fmt.Sprintf("%s/_/GoogleDeveloperProfile/data/batchexecute?rpcids=Ro0AYc&source-path=%%2Fbenefits&hl=en&authuser=%d&rt=c", googleBase, account)
	form := url.Values{
		"f.req": {`[[["Ro0AYc","[]",null,"generic"]]]`},
		"at":    {token},
	}
	rReq, err := http.NewRequestWithContext(ctx, http.MethodPost, rpcURL, strings.NewReader(form.Encode()))
	if err != nil {
		return googleProbeResult{}, false, err
	}
	rReq.Header.Set("Cookie", browser.Header(cookies, rpcURL, now))
	rReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rReq.Header.Set("Origin", googleBase)
	rReq.Header.Set("Referer", googleBase+"/benefits")
	rStatus, rBody, err := f.doRequest(rReq, maxJSONBytes)
	if ok, err := checkGoogleStatus(ctx, rStatus, err); !ok {
		return googleProbeResult{}, false, err
	}
	credits, wasUnapplied, err := parseGoogleDeveloperCredits(rBody, now)
	if err != nil {
		return googleProbeResult{}, false, err
	}
	return googleProbeResult{email: email, credits: credits, unapplied: wasUnapplied}, false, nil
}

func (f creditFetcher) fetchAntigravity(ctx context.Context, now time.Time) (*Credits, string, bool, error) {
	profiles, accessErr := f.store.CookieProfiles(ctx, []string{"me.developers.google.com", "accounts.google.com", "google.com"}, nil)
	if ctx.Err() != nil {
		return nil, "", false, ctx.Err()
	}
	targetEmail := readAntigravityEmail()
	type profileState struct {
		benefitsHeader string
		accounts       []googleAccount
		listTried      bool
		listMismatch   bool
		probed         map[int]bool
		emails         map[string]bool
	}
	states := make([]profileState, len(profiles))
	for i, p := range profiles {
		states[i].benefitsHeader = browser.Header(p.Cookies, googleBase+"/benefits", now)
	}
	var signedIn, rejected, unapplied, targetMatched bool
	var fallbackCredits *Credits

	loadAccounts := func(i int) error {
		if states[i].listTried {
			return nil
		}
		accounts, err := f.listGoogleAccounts(ctx, profiles[i].Cookies, now)
		if err != nil {
			return err
		}
		states[i].listTried = true
		states[i].accounts = accounts
		return nil
	}
	recordProbe := func(i, idx int, onlyEmail string) (*Credits, bool, error) {
		if states[i].probed[idx] {
			return nil, false, nil
		}
		res, skippedRPC, err := f.probeGoogleAccount(ctx, profiles[i].Cookies, states[i].benefitsHeader, idx, states[i].emails, onlyEmail, now)
		if err != nil || res.email == "" {
			if err == nil {
				if states[i].probed == nil {
					states[i].probed = make(map[int]bool)
				}
				states[i].probed[idx] = true
			}
			return nil, false, err
		}
		if !skippedRPC {
			if states[i].probed == nil {
				states[i].probed = make(map[int]bool)
			}
			states[i].probed[idx] = true
		}
		if states[i].emails == nil {
			states[i].emails = make(map[string]bool)
		}
		states[i].emails[res.email] = true
		signedIn = true
		if targetEmail != "" && res.email == targetEmail {
			targetMatched = true
			if res.credits != nil {
				return res.credits, true, nil
			}
			if res.unapplied {
				return nil, true, errGoogleCreditUnapplied
			}
			return nil, true, nil
		}
		if skippedRPC {
			return nil, false, nil
		}
		if res.credits != nil {
			if targetEmail == "" {
				return res.credits, false, nil
			}
			if fallbackCredits == nil {
				fallbackCredits = res.credits
			}
		}
		if res.unapplied {
			unapplied = true
		}
		return nil, false, nil
	}

	if targetEmail != "" {
		for i := range profiles {
			if states[i].benefitsHeader == "" {
				continue
			}
			if err := loadAccounts(i); err != nil {
				return nil, "", false, err
			}
			for _, acct := range states[i].accounts {
				if acct.email != targetEmail {
					continue
				}
				credits, matched, err := recordProbe(i, acct.index, targetEmail)
				if err != nil || credits != nil {
					return credits, "", false, err
				}
				if !matched {
					states[i].listMismatch = true
				}
			}
		}
	}

	for i := range profiles {
		if states[i].benefitsHeader == "" {
			rejected = true
			continue
		}
		if err := loadAccounts(i); err != nil {
			return nil, "", false, err
		}
		hasList := len(states[i].accounts) > 0
		if fallbackCredits != nil && hasList && !states[i].listMismatch {
			continue
		}
		var indices []int
		if hasList && !states[i].listMismatch {
			indices = make([]int, 0, len(states[i].accounts))
			for _, acct := range states[i].accounts {
				indices = append(indices, acct.index)
			}
		} else {
			indices = []int{0, 1, 2, 3, 4, 5, 6, 7}
			for _, acct := range states[i].accounts {
				if acct.index >= 8 {
					indices = append(indices, acct.index)
				}
			}
		}
		for _, idx := range indices {
			onlyEmail := ""
			if fallbackCredits != nil {
				onlyEmail = targetEmail
			}
			credits, _, err := recordProbe(i, idx, onlyEmail)
			if err != nil || credits != nil {
				return credits, "", false, err
			}
			if fallbackCredits != nil && hasList && !states[i].listMismatch {
				break
			}
		}
		if len(states[i].emails) == 0 {
			rejected = true
		}
	}
	if fallbackCredits != nil {
		return fallbackCredits, "", false, nil
	}
	if unapplied && !targetMatched {
		return nil, "", false, errGoogleCreditUnapplied
	}
	return nil, "", false, sessionOutcome(ctx, "Google Developer Program", "me.developers.google.com/benefits", signedIn, rejected, accessErr)
}

func isGoogleDenied(status int) bool {
	return (status >= 300 && status < 400) || status == http.StatusUnauthorized || status == http.StatusForbidden
}

func wizValue(html []byte, pattern *regexp.Regexp) string {
	m := pattern.FindSubmatch(html)
	if len(m) < 2 {
		return ""
	}
	var out string
	if json.Unmarshal(m[1], &out) != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func parseGoogleDeveloperCredits(body []byte, now time.Time) (*Credits, bool, error) {
	var rpcPayload string
	foundEntry := false
	for line := range bytes.SplitSeq(body, []byte("\n")) {
		if len(line) == 0 || line[0] != '[' {
			continue
		}
		var chunk []any
		if json.Unmarshal(line, &chunk) != nil {
			return nil, false, errors.New("Google Developer Program response invalid")
		}
		for _, item := range chunk {
			entry, ok := item.([]any)
			if !ok || len(entry) < 2 {
				continue
			}
			kind, _ := entry[0].(string)
			id, _ := entry[1].(string)
			if kind != "wrb.fr" || id != "Ro0AYc" {
				continue
			}
			foundEntry = true
			if len(entry) >= 3 {
				if s, ok := entry[2].(string); ok {
					rpcPayload = s
				}
			}
			break
		}
		if foundEntry {
			break
		}
	}
	if !foundEntry {
		return nil, false, errors.New("Google Developer Program response unrecognized")
	}
	// A per-account RPC error has no string payload, so continue to the next authuser.
	if rpcPayload == "" {
		return nil, false, nil
	}
	var outer []any
	if json.Unmarshal([]byte(rpcPayload), &outer) != nil || len(outer) == 0 {
		return nil, false, errors.New("Google Developer Program payload invalid")
	}
	if outer[0] == nil {
		return nil, false, nil
	}
	benefits, ok := outer[0].([]any)
	if !ok {
		return nil, false, errors.New("Google Developer Program benefits invalid")
	}
	unapplied := false
	for _, rawBenefit := range benefits {
		benefit, ok := rawBenefit.([]any)
		if !ok || len(benefit) == 0 {
			continue
		}
		if kind, ok := benefit[0].(float64); !ok || kind != 19 {
			continue
		}
		if len(benefit) <= 9 {
			return nil, false, errors.New("Google Developer Program benefit offer missing")
		}
		offer, ok := benefit[9].([]any)
		if !ok {
			return nil, false, errors.New("Google Developer Program benefit offer invalid")
		}
		var expTime time.Time
		if len(offer) > 1 {
			if sec, ok := parseGoogleSeconds(offer[1]); ok {
				expTime = time.Unix(sec, 0).UTC()
				if !expTime.After(now) {
					continue
				}
			}
		}
		if len(offer) <= 6 || offer[6] == nil {
			unapplied = true
			continue
		}
		billing, ok := offer[6].([]any)
		if !ok {
			return nil, false, errors.New("Google Developer Program billing invalid")
		}
		if len(billing) < 2 || billing[1] == nil {
			unapplied = true
			continue
		}
		grantCurr, grantAmt, err := parseGoogleMoney(billing[0])
		if err != nil || grantAmt <= 0 {
			return nil, false, errors.New("Google Developer Program grant invalid")
		}
		remCurr, remAmt, err := parseGoogleMoney(billing[1])
		if err != nil || remCurr != grantCurr {
			return nil, false, errors.New("Google Developer Program balance invalid")
		}
		var expires, issued string
		if !expTime.IsZero() {
			expires = expTime.Format(time.RFC3339)
		}
		if len(offer) > 16 {
			if sec, ok := parseGoogleSeconds(offer[16]); ok {
				issued = time.Unix(sec, 0).UTC().Format(time.RFC3339)
			}
		}
		item := grantItem{
			currency:  grantCurr,
			remaining: remAmt,
			granted:   grantAmt,
			issued:    issued,
			expires:   expires,
		}
		if credits := summarizeGrants([]grantItem{item}, now); credits != nil {
			return credits, false, nil
		}
	}
	return nil, unapplied, nil
}

func parseGoogleMoney(raw any) (string, float64, error) {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return "", 0, errors.New("invalid money")
	}
	curr, ok := arr[0].(string)
	if !ok || !currencyCode.MatchString(curr) {
		return "", 0, errors.New("invalid currency")
	}
	intPart := func(idx int) (int64, error) {
		if idx >= len(arr) || arr[idx] == nil {
			return 0, nil
		}
		n, ok := arr[idx].(float64)
		if !ok || !finite(n) || math.Trunc(n) != n {
			return 0, errors.New("invalid integer")
		}
		return int64(n), nil
	}
	units, err := intPart(1)
	if err != nil {
		return "", 0, err
	}
	nanos, err := intPart(2)
	if err != nil {
		return "", 0, err
	}
	return curr, float64(units) + float64(nanos)/1e9, nil
}

func parseGoogleSeconds(raw any) (int64, bool) {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return 0, false
	}
	n, ok := arr[0].(float64)
	if !ok || !validUnixFloat(n) || math.Trunc(n) != n {
		return 0, false
	}
	return int64(n), true
}

func validUnixFloat(v float64) bool {
	return finite(v) && v > 0 && v <= maxUnixTimestamp
}

func futureDateOnly(raw string, now time.Time) string {
	t, err := date(raw)
	if err != nil {
		return ""
	}
	if len(raw) == len(time.DateOnly) {
		if raw < now.In(time.Local).Format(time.DateOnly) {
			return ""
		}
		return raw
	}
	if !t.After(now) {
		return ""
	}
	return formatCalendarTime(t)
}

func statusError(service string, status int) error {
	switch {
	case status == http.StatusTooManyRequests:
		return fmt.Errorf("%s rate limited this request", service)
	case status >= 500:
		return fmt.Errorf("%s is temporarily unavailable", service)
	case status == http.StatusForbidden:
		return fmt.Errorf("%s denied billing access", service)
	default:
		return fmt.Errorf("%s returned HTTP %d", service, status)
	}
}

func finite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func safeHeaderToken(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}
