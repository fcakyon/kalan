package browser

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unicode/utf16"
)

func testChromeRoot(home string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Google", "Chrome")
	case "windows":
		return filepath.Join(home, "AppData", "Local", "Google", "Chrome", "User Data")
	default:
		return filepath.Join(home, ".config", "google-chrome")
	}
}

func testFirefoxProfilesRoot(home string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Firefox", "Profiles")
	case "windows":
		return filepath.Join(home, "AppData", "Roaming", "Mozilla", "Firefox", "Profiles")
	default:
		return filepath.Join(home, ".mozilla", "firefox")
	}
}

func buildBinaryCookies(records []struct {
	domain, name, path, value string
	expires                   time.Time
	flags                     uint32
}) []byte {
	var page bytes.Buffer
	page.Write([]byte{0x00, 0x00, 0x01, 0x00})
	binary.Write(&page, binary.LittleEndian, uint32(len(records)))

	var bodies [][]byte
	for _, r := range records {
		urlOff := 56
		urlBytes := append([]byte(r.domain), 0)
		nameOff := urlOff + len(urlBytes)
		nameBytes := append([]byte(r.name), 0)
		pathOff := nameOff + len(nameBytes)
		pathBytes := append([]byte(r.path), 0)
		valOff := pathOff + len(pathBytes)
		valBytes := append([]byte(r.value), 0)
		total := valOff + len(valBytes)

		rec := make([]byte, total)
		binary.LittleEndian.PutUint32(rec[0:4], uint32(total))
		binary.LittleEndian.PutUint32(rec[8:12], r.flags)
		binary.LittleEndian.PutUint32(rec[16:20], uint32(urlOff))
		binary.LittleEndian.PutUint32(rec[20:24], uint32(nameOff))
		binary.LittleEndian.PutUint32(rec[24:28], uint32(pathOff))
		binary.LittleEndian.PutUint32(rec[28:32], uint32(valOff))
		if !r.expires.IsZero() {
			exp := r.expires.Sub(coreDataEpoch).Seconds()
			binary.LittleEndian.PutUint64(rec[40:48], math.Float64bits(exp))
		}
		copy(rec[urlOff:], urlBytes)
		copy(rec[nameOff:], nameBytes)
		copy(rec[pathOff:], pathBytes)
		copy(rec[valOff:], valBytes)
		bodies = append(bodies, rec)
	}
	offset := 8 + 4*len(bodies)
	for _, b := range bodies {
		binary.Write(&page, binary.LittleEndian, uint32(offset))
		offset += len(b)
	}
	for _, b := range bodies {
		page.Write(b)
	}

	var out bytes.Buffer
	out.WriteString("cook")
	binary.Write(&out, binary.BigEndian, uint32(1))
	binary.Write(&out, binary.BigEndian, uint32(page.Len()))
	out.Write(page.Bytes())
	return out.Bytes()
}

func encryptCBC(t *testing.T, prefix string, key []byte, hostKey, value string, dbVersion int) []byte {
	t.Helper()
	var plain []byte
	if dbVersion >= 24 {
		sum := sha256.Sum256([]byte(hostKey))
		plain = append(plain, sum[:]...)
	}
	plain = append(plain, []byte(value)...)
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	plain = append(plain, bytes.Repeat([]byte{byte(pad)}, pad)...)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]byte, len(plain))
	iv := bytes.Repeat([]byte{0x20}, aes.BlockSize)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, plain)
	return append([]byte(prefix), out...)
}

func encryptGCM(t *testing.T, key []byte, hostKey, value string, dbVersion int) []byte {
	t.Helper()
	var plain []byte
	if dbVersion >= 24 {
		sum := sha256.Sum256([]byte(hostKey))
		plain = append(plain, sum[:]...)
	}
	plain = append(plain, []byte(value)...)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := bytes.Repeat([]byte{0x07}, 12)
	return append(append([]byte("v10"), nonce...), aead.Seal(nil, nonce, plain, nil)...)
}

func encodeSnappyRaw(data []byte) []byte {
	var out [binary.MaxVarintLen32]byte
	n := binary.PutUvarint(out[:], uint64(len(data)))
	buf := append([]byte(nil), out[:n]...)
	// Single literal chunk for small test payloads.
	if len(data) <= 60 {
		buf = append(buf, byte((len(data)-1)<<2))
	} else {
		buf = append(buf, 60<<2, byte(len(data)-1))
	}
	return append(buf, data...)
}

func encodeMozLZ4Literals(data []byte) []byte {
	var out bytes.Buffer
	out.Write(mozLZ4Magic)
	binary.Write(&out, binary.LittleEndian, uint32(len(data)))
	if len(data) < 15 {
		out.WriteByte(byte(len(data) << 4))
	} else {
		out.WriteByte(0xf0)
		rem := len(data) - 15
		for rem >= 255 {
			out.WriteByte(255)
			rem -= 255
		}
		out.WriteByte(byte(rem))
	}
	out.Write(data)
	return out.Bytes()
}

func encodeLevelDBLogRecord(payload []byte) []byte {
	var buf bytes.Buffer
	binary.Write(&buf, binary.LittleEndian, levelDBMaskedCRC32(append([]byte{1}, payload...)))
	binary.Write(&buf, binary.LittleEndian, uint16(len(payload)))
	buf.WriteByte(1) // FULL
	buf.Write(payload)
	return buf.Bytes()
}

func encodeWriteBatch(seq uint64, ops []struct {
	del bool
	key []byte
	val []byte
}) []byte {
	var buf bytes.Buffer
	binary.Write(&buf, binary.LittleEndian, seq)
	binary.Write(&buf, binary.LittleEndian, uint32(len(ops)))
	writeBytes := func(b []byte) {
		var tmp [binary.MaxVarintLen32]byte
		n := binary.PutUvarint(tmp[:], uint64(len(b)))
		buf.Write(tmp[:n])
		buf.Write(b)
	}
	for _, op := range ops {
		if op.del {
			buf.WriteByte(0)
			writeBytes(op.key)
		} else {
			buf.WriteByte(1)
			writeBytes(op.key)
			writeBytes(op.val)
		}
	}
	return buf.Bytes()
}

func encodeUTF16LE(s string) []byte {
	codes := utf16.Encode([]rune(s))
	out := make([]byte, len(codes)*2)
	for i, c := range codes {
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], c)
	}
	return out
}

type testCookieRow struct {
	host, name, path, plain string
	enc                     []byte
	expiresUTC              int64
	secure, httpOnly        int
}

func makeChromiumCookieDB(t *testing.T, path string, version int, wal bool, rows []testCookieRow) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if wal {
		if _, err := db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`CREATE TABLE meta (key TEXT, value TEXT); CREATE TABLE cookies (host_key TEXT, name TEXT, path TEXT, expires_utc INTEGER, is_secure INTEGER, is_httponly INTEGER, value TEXT, encrypted_value BLOB);`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO meta VALUES ('version', ?)`, version); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO cookies VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, r.host, r.name, r.path, r.expiresUTC, r.secure, r.httpOnly, r.plain, r.enc); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBinaryCookiesParsing(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	raw := buildBinaryCookies([]struct {
		domain, name, path, value string
		expires                   time.Time
		flags                     uint32
	}{
		{".claude.com", "sessionKey", "/", "sk-valid", now.Add(time.Hour), 0x5},
		{".claude.com", "expired", "/", "sk-old", now.Add(-time.Hour), 0x1},
		{".example.com", "other", "/", "ignored", now.Add(time.Hour), 0x0},
	})
	cookies, err := parseBinaryCookies(raw, []string{"claude.com"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(cookies) != 1 || cookies[0].Name != "sessionKey" || cookies[0].Value != "sk-valid" || !cookies[0].Secure || !cookies[0].HTTPOnly || cookies[0].HostOnly {
		t.Fatalf("unexpected cookies: %+v", cookies)
	}
	if _, err := parseBinaryCookies(raw[:10], []string{"claude.com"}, now); err == nil {
		t.Fatal("expected error for truncated binarycookies")
	}
	if _, err := parseBinaryCookies([]byte("nope12345678"), []string{"claude.com"}, now); err == nil {
		t.Fatal("expected error for bad magic")
	}
}

func TestChromiumCryptoAndSQLite(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	futureWebKit := (now.Add(24*time.Hour).Unix() + 11644473600) * 1_000_000
	newerWebKit := (now.Add(48*time.Hour).Unix() + 11644473600) * 1_000_000
	cbcKey, err := deriveChromiumCBCKey("test-secret", 1003)
	if err != nil {
		t.Fatal(err)
	}

	// CBC v23 and v24 round-trip and host-binding rejection.
	if got, ok := decryptChromiumCBC(encryptCBC(t, "v10", cbcKey, ".claude.com", "val23", 23), cbcKey, ".claude.com", 23); !ok || got != "val23" {
		t.Fatalf("v23 CBC decrypt failed: %q %v", got, ok)
	}
	enc24 := encryptCBC(t, "v10", cbcKey, ".claude.com", "val24", 24)
	if got, ok := decryptChromiumCBC(enc24, cbcKey, ".claude.com", 24); !ok || got != "val24" {
		t.Fatalf("v24 CBC decrypt failed: %q %v", got, ok)
	}
	if _, ok := decryptChromiumCBC(enc24, cbcKey, ".evil.com", 24); ok {
		t.Fatal("v24 CBC accepted mismatched host_key")
	}

	// GCM v24 round-trip and host-binding rejection.
	gcmKey := bytes.Repeat([]byte{0x42}, 32)
	gcmEnc := encryptGCM(t, gcmKey, "platform.claude.com", "gcm-val", 24)
	if got, ok := decryptChromiumGCM(gcmEnc, gcmKey, "platform.claude.com", 24); !ok || got != "gcm-val" {
		t.Fatalf("v24 GCM decrypt failed: %q %v", got, ok)
	}
	if _, ok := decryptChromiumGCM(gcmEnc, gcmKey, "other.claude.com", 24); ok {
		t.Fatal("v24 GCM accepted mismatched host_key")
	}

	// End-to-end WAL SQLite merge (Network/Cookies vs Cookies), far-future expiry, and lazy key lookup.
	// Use v11 on CBC platforms so Linux routes through keyProvider rather than the v10 peanuts key.
	storeKey := cbcKey
	encryptCookie := func(host, val string) []byte {
		return encryptCBC(t, "v11", cbcKey, host, val, 24)
	}
	if runtime.GOOS == "windows" {
		storeKey = gcmKey
		encryptCookie = func(host, val string) []byte {
			return encryptGCM(t, gcmKey, host, val, 24)
		}
	}

	home := t.TempDir()
	root := testChromeRoot(home)
	netDB := filepath.Join(root, "Default", "Network", "Cookies")
	legDB := filepath.Join(root, "Default", "Cookies")
	farFutureWebKit := (time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC).Unix() + 11644473600) * 1_000_000
	makeChromiumCookieDB(t, netDB, 24, true, []testCookieRow{
		{".claude.com", "sessionKey", "/", "", encryptCookie(".claude.com", "net-val"), futureWebKit, 1, 1},
		{".claude.com", "farFuture", "/", "", encryptCookie(".claude.com", "year-2500"), farFutureWebKit, 1, 1},
	})
	makeChromiumCookieDB(t, legDB, 24, false, []testCookieRow{
		{".claude.com", "sessionKey", "/", "", encryptCookie(".claude.com", "newer-leg-val"), newerWebKit, 1, 1},
	})

	calls := 0
	store := &Store{
		homeDirs: []string{home},
		now:      func() time.Time { return now },
		keys:     newKeyCache(),
		keyProvider: func(_ context.Context, _ browserRoot) ([]byte, error) {
			calls++
			return storeKey, nil
		},
	}

	// Required cookie absent: keyProvider must never be called.
	profiles, _ := store.CookieProfiles(t.Context(), []string{"claude.com"}, []string{"missingCookie"})
	if len(profiles) != 0 || calls != 0 {
		t.Fatalf("expected lazy skip, got profiles=%d calls=%d", len(profiles), calls)
	}

	profiles, accessErr := store.CookieProfiles(t.Context(), []string{"claude.com"}, []string{"sessionKey"})
	if accessErr != nil {
		t.Fatalf("unexpected access error: %v", accessErr)
	}
	if len(profiles) != 1 || len(profiles[0].Cookies) != 2 {
		t.Fatalf("unexpected merged cookies: %+v", profiles)
	}
	byName := make(map[string]Cookie, len(profiles[0].Cookies))
	for _, c := range profiles[0].Cookies {
		byName[c.Name] = c
	}
	if byName["sessionKey"].Value != "newer-leg-val" || byName["farFuture"].Value != "year-2500" || byName["farFuture"].Expires.Year() != 2500 {
		t.Fatalf("unexpected merged cookie values: %+v", byName)
	}
	if calls != 1 {
		t.Fatalf("expected 1 key lookup, got %d", calls)
	}

	// Verify ErrAccessDenied propagates cleanly in AccessError.
	deniedStore := &Store{
		homeDirs: []string{home},
		now:      func() time.Time { return now },
		keys:     newKeyCache(),
		keyProvider: func(_ context.Context, _ browserRoot) ([]byte, error) {
			return nil, ErrAccessDenied
		},
	}
	_, accessErr = deniedStore.CookieProfiles(t.Context(), []string{"claude.com"}, []string{"sessionKey"})
	if accessErr == nil || !errors.Is(accessErr, ErrAccessDenied) {
		t.Fatalf("expected ErrAccessDenied, got %v", accessErr)
	}

	// Verify Linux v10 cookies decrypt with the peanuts key without querying keyProvider.
	if runtime.GOOS == "linux" {
		peanutsKey, err := deriveChromiumCBCKey("peanuts", 1)
		if err != nil {
			t.Fatal(err)
		}
		v10Home := t.TempDir()
		v10DB := filepath.Join(testChromeRoot(v10Home), "Default", "Network", "Cookies")
		makeChromiumCookieDB(t, v10DB, 24, false, []testCookieRow{
			{".claude.com", "sessionKey", "/", "", encryptCBC(t, "v10", peanutsKey, ".claude.com", "peanuts-val", 24), futureWebKit, 1, 1},
		})
		v10Calls := 0
		v10Store := &Store{
			homeDirs: []string{v10Home},
			now:      func() time.Time { return now },
			keys:     newKeyCache(),
			keyProvider: func(_ context.Context, _ browserRoot) ([]byte, error) {
				v10Calls++
				return nil, ErrAccessDenied
			},
		}
		got, err := v10Store.CookieProfiles(t.Context(), []string{"claude.com"}, []string{"sessionKey"})
		if err != nil || len(got) != 1 || len(got[0].Cookies) != 1 || got[0].Cookies[0].Value != "peanuts-val" || v10Calls != 0 {
			t.Fatalf("unexpected Linux v10 cookies: %+v err=%v calls=%d", got, err, v10Calls)
		}
	}
}

func TestGeckoCookiesSessionstoreAndLocalStorage(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	home := t.TempDir()
	profileDir := filepath.Join(testFirefoxProfilesRoot(home), "abc.default-release")
	if err := os.MkdirAll(filepath.Join(profileDir, "sessionstore-backups"), 0700); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(profileDir, "cookies.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE moz_cookies (host TEXT, name TEXT, path TEXT, value TEXT, expiry INTEGER, isSecure INTEGER, isHttpOnly INTEGER, originAttributes TEXT);`); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO moz_cookies VALUES
		('.google.com', 'SID', '/', 'active-default', ?, 1, 1, ''),
		('.google.com', 'DEAD', '/', 'expired-sql', ?, 1, 1, ''),
		('.google.com', 'SID', '/', 'container-sid', ?, 1, 1, '^userContextId=1')`,
		now.Add(time.Hour).Unix(), now.Add(-time.Hour).Unix(), now.Add(time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	// Sessionstore tries to resurrect DEAD (must be ignored) and adds SESS (must be included).
	sessionJSON := `{"cookies":[
		{"host":".google.com","name":"DEAD","path":"/","value":"resurrected","secure":true},
		{"host":".google.com","name":"SESS","path":"/","value":"live-session","secure":true,"httponly":true},
		{"host":".google.com","name":"PART","path":"/","value":"skip","isPartitioned":true}
	]}`
	if err := os.WriteFile(filepath.Join(profileDir, "sessionstore-backups", "recovery.jsonlz4"), encodeMozLZ4Literals([]byte(sessionJSON)), 0600); err != nil {
		t.Fatal(err)
	}

	groups, err := readGeckoCookies(dbPath, profileDir, []string{"google.com"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 {
		t.Fatalf("unexpected gecko groups: %+v", groups)
	}
	gotDefault := make(map[string]string)
	for _, c := range groups[0] {
		gotDefault[c.Name] = c.Value
	}
	if gotDefault["SID"] != "active-default" || gotDefault["SESS"] != "live-session" || gotDefault["DEAD"] != "" || gotDefault["PART"] != "" {
		t.Fatalf("unexpected default container cookies: %+v", gotDefault)
	}
	if len(groups[1]) != 1 || groups[1][0].Value != "container-sid" {
		t.Fatalf("unexpected container cookies: %+v", groups[1])
	}

	// Firefox LSNG data.sqlite with Snappy compression and UTF-8 non-ASCII value.
	lsPath := filepath.Join(profileDir, "storage", "default", "https+++platform.openai.com", "ls", "data.sqlite")
	if err := os.MkdirAll(filepath.Dir(lsPath), 0700); err != nil {
		t.Fatal(err)
	}
	lsDB, err := sql.Open("sqlite", lsPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lsDB.Exec(`CREATE TABLE data (key TEXT, value BLOB, compression_type INTEGER, conversion_type INTEGER);`); err != nil {
		t.Fatal(err)
	}
	if _, err := lsDB.Exec(`INSERT INTO data VALUES ('oai-auth:onboard', ?, 1, 1)`, encodeSnappyRaw([]byte(`{"accessToken":"tok-gecko-ç"}`))); err != nil {
		t.Fatal(err)
	}
	lsDB.Close()

	val, ok, err := readGeckoLSValue(lsPath, "oai-auth:onboard")
	if err != nil || !ok || val != `{"accessToken":"tok-gecko-ç"}` {
		t.Fatalf("unexpected gecko localStorage value: %q %v %v", val, ok, err)
	}

	// Firefox 142+ (PRAGMA user_version = 16) stores expiry in Unix milliseconds.
	v16DBPath := filepath.Join(profileDir, "cookies-v16.sqlite")
	v16DB, err := sql.Open("sqlite", v16DBPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v16DB.Exec(`PRAGMA user_version=16; CREATE TABLE moz_cookies (host TEXT, name TEXT, path TEXT, value TEXT, expiry INTEGER, isSecure INTEGER, isHttpOnly INTEGER, originAttributes TEXT);`); err != nil {
		t.Fatal(err)
	}
	_, err = v16DB.Exec(`INSERT INTO moz_cookies VALUES ('.google.com', 'OLD_MS', '/', 'old', ?, 1, 1, ''), ('.google.com', 'LIVE_MS', '/', 'live', ?, 1, 1, '')`,
		now.Add(-time.Hour).UnixMilli(), now.Add(time.Hour).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	v16DB.Close()
	v16Groups, err := readGeckoCookies(v16DBPath, t.TempDir(), []string{"google.com"}, now)
	if err != nil || len(v16Groups) != 1 || len(v16Groups[0]) != 1 || v16Groups[0][0].Name != "LIVE_MS" {
		t.Fatalf("unexpected v16 gecko cookies: %+v %v", v16Groups, err)
	}
}

func TestLevelDBLocalStorage(t *testing.T) {
	dir := t.TempDir()
	key1 := append([]byte("_https://platform.openai.com^0\x00\x01"), []byte("oai-auth:onboard")...)
	key2 := append([]byte("_https://platform.openai.com\x00\x00"), encodeUTF16LE("other-key")...)
	valOld := append([]byte{1}, []byte(`{"accessToken":"old"}`)...)
	valNew := append([]byte{0}, encodeUTF16LE(`{"accessToken":"new"}`)...)

	var logBuf bytes.Buffer
	logBuf.Write(encodeLevelDBLogRecord(encodeWriteBatch(1, []struct {
		del bool
		key []byte
		val []byte
	}{
		{key: key1, val: valOld},
		{key: key2, val: valOld},
	})))
	logBuf.Write(encodeLevelDBLogRecord(encodeWriteBatch(5, []struct {
		del bool
		key []byte
		val []byte
	}{
		{key: key1, val: valNew},
		{del: true, key: key2},
	})))
	if err := os.WriteFile(filepath.Join(dir, "000003.log"), logBuf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	got, ok, err := readLevelDBLocalStorageValue(dir, "https://platform.openai.com", "oai-auth:onboard")
	if err != nil || !ok || got != `{"accessToken":"new"}` {
		t.Fatalf("got %q %v %v", got, ok, err)
	}
	if _, ok, _ := readLevelDBLocalStorageValue(dir, "https://platform.openai.com", "other-key"); ok {
		t.Fatal("deleted key should not be returned")
	}

	// Verify Snappy-compressed SSTable (.ldb) with manifest selection.
	sstDir := t.TempDir()
	internalKey := append(append([]byte(nil), key1...), make([]byte, 8)...)
	binary.LittleEndian.PutUint64(internalKey[len(key1):], (10<<8)|1)
	var dataBlock bytes.Buffer
	var tmp [binary.MaxVarintLen32]byte
	dataBlock.WriteByte(0) // shared
	n := binary.PutUvarint(tmp[:], uint64(len(internalKey)))
	dataBlock.Write(tmp[:n])
	n = binary.PutUvarint(tmp[:], uint64(len(valNew)))
	dataBlock.Write(tmp[:n])
	dataBlock.Write(internalKey)
	dataBlock.Write(valNew)
	binary.Write(&dataBlock, binary.LittleEndian, uint32(0)) // restart 0
	binary.Write(&dataBlock, binary.LittleEndian, uint32(1)) // restart count

	compressed := encodeSnappyRaw(dataBlock.Bytes())
	var sst bytes.Buffer
	sst.Write(compressed)
	sst.WriteByte(1) // Snappy
	sst.Write(make([]byte, 4))

	idxOffset := sst.Len()
	var idxBlock bytes.Buffer
	var handleBuf bytes.Buffer
	n = binary.PutUvarint(tmp[:], 0)
	handleBuf.Write(tmp[:n])
	n = binary.PutUvarint(tmp[:], uint64(len(compressed)))
	handleBuf.Write(tmp[:n])
	idxBlock.WriteByte(0)
	idxBlock.WriteByte(1)
	n = binary.PutUvarint(tmp[:], uint64(handleBuf.Len()))
	idxBlock.Write(tmp[:n])
	idxBlock.WriteByte('z')
	idxBlock.Write(handleBuf.Bytes())
	binary.Write(&idxBlock, binary.LittleEndian, uint32(0))
	binary.Write(&idxBlock, binary.LittleEndian, uint32(1))
	sst.Write(idxBlock.Bytes())
	sst.WriteByte(0) // uncompressed
	sst.Write(make([]byte, 4))

	var footer [levelDBFooterSize]byte
	fPos := 0
	fPos += binary.PutUvarint(footer[fPos:], 0)
	fPos += binary.PutUvarint(footer[fPos:], 0)
	fPos += binary.PutUvarint(footer[fPos:], uint64(idxOffset))
	fPos += binary.PutUvarint(footer[fPos:], uint64(idxBlock.Len()))
	binary.LittleEndian.PutUint64(footer[40:48], levelDBTableMagic)
	sst.Write(footer[:])

	if err := os.WriteFile(filepath.Join(sstDir, "000005.ldb"), sst.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	got, ok, err = readLevelDBLocalStorageValue(sstDir, "https://platform.openai.com", "oai-auth:onboard")
	if err != nil || !ok || got != `{"accessToken":"new"}` {
		t.Fatalf("SSTable read failed: %q %v %v", got, ok, err)
	}

	// Build a manifest referencing table 5 (live) and ignoring orphan table 9.
	var edit bytes.Buffer
	edit.WriteByte(2) // logNumber = 6
	edit.WriteByte(6)
	edit.WriteByte(3) // nextFileNumber = 7
	edit.WriteByte(7)
	edit.WriteByte(4) // lastSequence = 10
	edit.WriteByte(10)
	edit.WriteByte(7) // addFile level 0, number 5, size 1, "" ""
	edit.WriteByte(0)
	edit.WriteByte(5)
	edit.WriteByte(1)
	edit.WriteByte(0)
	edit.WriteByte(0)
	if err := os.WriteFile(filepath.Join(sstDir, "MANIFEST-000001"), encodeLevelDBLogRecord(edit.Bytes()), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sstDir, "CURRENT"), []byte("MANIFEST-000001\n"), 0600); err != nil {
		t.Fatal(err)
	}
	live, err := liveLevelDBFiles(sstDir, []string{"CURRENT", "MANIFEST-000001", "000005.ldb", "000009.ldb"})
	if err != nil || len(live) != 1 || live[0] != "000005.ldb" {
		t.Fatalf("unexpected live files: %v %v", live, err)
	}
	// Cross-site partitioned StorageKeys must be rejected.
	partKey := append([]byte("_https://platform.openai.com^0https://other.example\x00\x01"), []byte("oai-auth:onboard")...)
	if _, _, ok := decodeLocalStorageKey(partKey); ok {
		t.Fatal("cross-site partitioned key should be ignored")
	}
}

func TestHeaderSelectionAndSafety(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cookies := []Cookie{
		{Domain: "google.com", HostOnly: false, Name: "root", Path: "/", Value: "1", Secure: true, Expires: now.Add(time.Hour)},
		{Domain: "me.developers.google.com", HostOnly: true, Name: "host", Path: "/benefits", Value: "2", Secure: true},
		{Domain: "developers.google.com", HostOnly: false, Name: "sub", Path: "/benefits", Value: "3", Secure: true},
		{Domain: "me.developers.google.com", HostOnly: true, Name: "wrongpath", Path: "/benefit", Value: "4", Secure: true},
		{Domain: "me.developers.google.com", HostOnly: true, Name: "badval", Path: "/", Value: "a\r\nb", Secure: true},
		{Domain: "me.developers.google.com", HostOnly: true, Name: "semicolon", Path: "/", Value: "x; sessionKey=evil", Secure: true},
		{Domain: "me.developers.google.com", HostOnly: true, Name: "bad=name", Path: "/", Value: "x", Secure: true},
		{Domain: "me.developers.google.com", HostOnly: true, Name: "expired", Path: "/", Value: "5", Expires: now.Add(-time.Second)},
		{Domain: "othergoogle.com", HostOnly: false, Name: "spoof", Path: "/", Value: "6"},
	}
	got := Header(cookies, "https://me.developers.google.com/benefits?authuser=0", now)
	want := "host=2; sub=3; root=1"
	if got != want {
		t.Fatalf("Header got %q, want %q", got, want)
	}
	if httpGot := Header(cookies, "http://me.developers.google.com/benefits", now); httpGot != "" {
		t.Fatalf("secure cookies leaked over HTTP: %q", httpGot)
	}
	if domainMatches("notclaude.com", []string{"claude.com"}) || domainMatches("claude.com.example", []string{"claude.com"}) {
		t.Fatal("domainMatches matched lookalike domain")
	}
	if !domainMatches(".claude.com", []string{"claude.com"}) || !domainMatches("platform.claude.com", []string{"claude.com"}) {
		t.Fatal("domainMatches rejected valid domain")
	}
}
