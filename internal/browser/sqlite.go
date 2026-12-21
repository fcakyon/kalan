package browser

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type profileMeta struct {
	Name      string `json:"name"`
	GivenName string `json:"gaia_given_name"`
	UserName  string `json:"user_name"`
}

func loadChromiumProfileMeta(rootDir string) map[string]profileMeta {
	raw, err := os.ReadFile(filepath.Join(rootDir, "Local State"))
	if err != nil {
		return nil
	}
	var state struct {
		Profile struct {
			InfoCache map[string]profileMeta `json:"info_cache"`
		} `json:"profile"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil
	}
	return state.Profile.InfoCache
}

type cookieIdentity struct {
	name     string
	domain   string
	path     string
	hostOnly bool
}

func openSQLiteCopy(srcPath string) (*sql.DB, func(), error) {
	tmpDir, dstPath, err := copySQLite(srcPath)
	if err != nil {
		return nil, nil, err
	}
	db, err := sql.Open("sqlite", dstPath)
	if err != nil {
		os.RemoveAll(tmpDir)
		return nil, nil, err
	}
	return db, func() {
		db.Close()
		os.RemoveAll(tmpDir)
	}, nil
}

func (s *Store) readChromiumCookieProfiles(
	ctx context.Context,
	root browserRoot,
	domains, required []string,
	now time.Time,
) ([]CookieProfile, error) {
	dirs, err := sortedChromiumProfileDirs(root.Dir)
	if err != nil {
		return nil, err
	}
	var metaMap map[string]profileMeta
	if !s.filterAll() {
		metaMap = loadChromiumProfileMeta(root.Dir)
	}
	decrypt, decryptErr := s.chromiumDecryptor(ctx, root)
	var profiles []CookieProfile
	var firstErr error
	for _, dir := range dirs {
		if !s.matchesProfile(dir, metaMap[dir]) {
			continue
		}
		merged := make(map[cookieIdentity]Cookie)
		// Later expiry wins when both Network/Cookies and legacy Cookies hold the same cookie.
		for _, rel := range []string{filepath.Join("Network", "Cookies"), "Cookies"} {
			dbPath := filepath.Join(root.Dir, dir, rel)
			cookies, err := readChromiumCookies(dbPath, domains, required, now, decrypt)
			if err != nil {
				if errors.Is(err, os.ErrPermission) {
					firstErr = os.ErrPermission
				}
				continue
			}
			for _, c := range cookies {
				id := cookieIdentity{c.Name, c.Domain, c.Path, c.HostOnly}
				prev, exists := merged[id]
				if !exists || (!c.Expires.IsZero() && (prev.Expires.IsZero() || c.Expires.After(prev.Expires))) {
					merged[id] = c
				}
			}
		}
		if len(merged) == 0 {
			continue
		}
		list := make([]Cookie, 0, len(merged))
		for _, c := range merged {
			list = append(list, c)
		}
		profiles = append(profiles, CookieProfile{Cookies: list})
	}
	if firstErr == nil {
		firstErr = decryptErr()
	}
	return profiles, firstErr
}

func readChromiumCookies(
	dbPath string,
	domains, required []string,
	now time.Time,
	decrypt func([]byte, string, int) (string, bool),
) ([]Cookie, error) {
	db, cleanup, err := openSQLiteCopy(dbPath)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	var versionRaw string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key = 'version'`).Scan(&versionRaw); err != nil {
		return nil, err
	}
	dbVersion, err := strconv.Atoi(strings.TrimSpace(versionRaw))
	if err != nil {
		return nil, err
	}

	where, args := domainLikeClause("host_key", domains)
	rows, err := db.Query(`SELECT host_key, name, path, expires_utc, is_secure, is_httponly, value, encrypted_value FROM cookies WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type rawCookie struct {
		hostKey  string
		name     string
		path     string
		expires  time.Time
		secure   bool
		httpOnly bool
		plain    string
		enc      []byte
	}
	var candidates []rawCookie
	presentNames := make(map[string]bool)
	for rows.Next() {
		var (
			rc      rawCookie
			expUTC  int64
			secInt  int
			httpInt int
			plain   sql.NullString
		)
		if err := rows.Scan(&rc.hostKey, &rc.name, &rc.path, &expUTC, &secInt, &httpInt, &plain, &rc.enc); err != nil {
			continue
		}
		if !domainMatches(rc.hostKey, domains) {
			continue
		}
		if expUTC > 0 {
			sec := expUTC/1_000_000 - 11644473600
			usec := expUTC % 1_000_000
			if sec <= 0 {
				continue
			}
			rc.expires = time.Unix(sec, usec*1000).UTC()
			if !rc.expires.After(now) {
				continue
			}
		}
		rc.secure = secInt != 0
		rc.httpOnly = httpInt != 0
		if plain.Valid {
			rc.plain = plain.String
		}
		if rc.plain == "" && len(rc.enc) == 0 {
			continue
		}
		presentNames[rc.name] = true
		candidates = append(candidates, rc)
	}
	// Avoid Keychain prompts when the profile does not even contain the required cookie names.
	for _, name := range required {
		if !presentNames[name] {
			return nil, nil
		}
	}
	var cookies []Cookie
	for _, rc := range candidates {
		value := rc.plain
		if value == "" && len(rc.enc) > 0 {
			var ok bool
			value, ok = decrypt(rc.enc, rc.hostKey, dbVersion)
			if !ok || value == "" {
				continue
			}
		}
		cookies = append(cookies, newCookie(rc.hostKey, rc.name, rc.path, value, rc.expires, rc.secure, rc.httpOnly))
	}
	return cookies, nil
}

func domainLikeClause(column string, patterns []string) (string, []any) {
	if len(patterns) == 0 {
		return "1=1", nil
	}
	var reduced []string
	for _, raw := range patterns {
		needle := normalizeDomain(raw)
		if needle != "" && !slices.Contains(reduced, needle) {
			reduced = append(reduced, needle)
		}
	}
	slices.SortFunc(reduced, func(a, b string) int { return len(a) - len(b) })
	var kept []string
	for _, needle := range reduced {
		subsumed := false
		for _, shorter := range kept {
			if strings.Contains(needle, shorter) {
				subsumed = true
				break
			}
		}
		if !subsumed {
			kept = append(kept, needle)
		}
	}
	if len(kept) == 0 {
		return "1=1", nil
	}
	repl := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	clauses := make([]string, 0, len(kept))
	args := make([]any, 0, len(kept))
	for _, needle := range kept {
		clauses = append(clauses, column+` LIKE ? ESCAPE '\'`)
		args = append(args, "%"+repl.Replace(needle)+"%")
	}
	return strings.Join(clauses, " OR "), args
}

func (s *Store) readGeckoCookieProfiles(root browserRoot, domains []string, now time.Time) ([]CookieProfile, error) {
	dirs, err := sortedGeckoProfileDirs(root.Dir)
	if err != nil {
		return nil, err
	}
	var profiles []CookieProfile
	var permErr error
	for _, dir := range dirs {
		if !s.matchesProfile(dir, profileMeta{}) {
			continue
		}
		profileDir := filepath.Join(root.Dir, dir)
		dbPath := filepath.Join(profileDir, "cookies.sqlite")
		groups, err := readGeckoCookies(dbPath, profileDir, domains, now)
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				permErr = os.ErrPermission
			}
			continue
		}
		for _, cookies := range groups {
			profiles = append(profiles, CookieProfile{Cookies: cookies})
		}
	}
	return profiles, permErr
}

func readGeckoCookies(dbPath, profileDir string, domains []string, now time.Time) ([][]Cookie, error) {
	db, cleanup, err := openSQLiteCopy(dbPath)
	if err != nil {
		return nil, err
	}

	var userVersion int
	_ = db.QueryRow(`PRAGMA user_version`).Scan(&userVersion)
	expiryIsMillis := userVersion >= 16

	hasOriginAttrs := false
	infoRows, err := db.Query(`PRAGMA table_info(moz_cookies)`)
	if err != nil {
		cleanup()
		return nil, err
	}
	for infoRows.Next() {
		var (
			cid     int
			name    string
			colType string
			notNull int
			dflt    sql.NullString
			pk      int
		)
		if infoRows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk) == nil && name == "originAttributes" {
			hasOriginAttrs = true
		}
	}
	infoRows.Close()

	attrCol := "''"
	if hasOriginAttrs {
		attrCol = "originAttributes"
	}
	where, args := domainLikeClause("host", domains)
	rows, err := db.Query(`SELECT host, name, path, value, expiry, isSecure, isHttpOnly, `+attrCol+` FROM moz_cookies WHERE `+where, args...)
	if err != nil {
		cleanup()
		return nil, err
	}

	type geckoKey struct {
		host, name, path, originAttrs string
	}
	seen := make(map[geckoKey]bool)
	grouped := make(map[string][]Cookie)
	for rows.Next() {
		var (
			host, name, path, value, originAttrs string
			expiry                               int64
			secInt, httpInt                      int
		)
		if err := rows.Scan(&host, &name, &path, &value, &expiry, &secInt, &httpInt, &originAttrs); err != nil {
			continue
		}
		if !domainMatches(host, domains) {
			continue
		}
		// Track even expired SQLite rows so sessionstore recovery cannot resurrect them.
		seen[geckoKey{host, name, path, originAttrs}] = true
		var exp time.Time
		if expiry > 0 {
			if expiryIsMillis {
				exp = time.UnixMilli(expiry).UTC()
			} else {
				exp = time.Unix(expiry, 0).UTC()
			}
			if !exp.After(now) {
				continue
			}
		}
		grouped[originAttrs] = append(grouped[originAttrs], newCookie(host, name, path, value, exp, secInt != 0, httpInt != 0))
	}
	rows.Close()
	cleanup()

	for _, sc := range readGeckoSessionCookies(profileDir, domains, now) {
		k := geckoKey{sc.host, sc.cookie.Name, sc.cookie.Path, ""}
		if seen[k] {
			continue
		}
		seen[k] = true
		grouped[""] = append(grouped[""], sc.cookie)
	}

	attrs := slices.SortedFunc(maps.Keys(grouped), func(a, b string) int {
		if a == "" && b != "" {
			return -1
		}
		if b == "" && a != "" {
			return 1
		}
		return strings.Compare(a, b)
	})
	groups := make([][]Cookie, 0, len(attrs))
	for _, attr := range attrs {
		if len(grouped[attr]) > 0 {
			groups = append(groups, grouped[attr])
		}
	}
	return groups, nil
}

type geckoSessionCookie struct {
	host   string
	cookie Cookie
}

type geckoSessionEntry struct {
	Host             string         `json:"host"`
	Name             string         `json:"name"`
	Path             string         `json:"path"`
	Value            *string        `json:"value"`
	Expiry           *float64       `json:"expiry"`
	Secure           bool           `json:"secure"`
	HTTPOnly         bool           `json:"httponly"`
	IsPartitioned    *bool          `json:"isPartitioned"`
	OriginAttributes map[string]any `json:"originAttributes"`
}

func readGeckoSessionCookies(profileDir string, domains []string, now time.Time) []geckoSessionCookie {
	candidates := []string{
		filepath.Join(profileDir, "sessionstore-backups", "recovery.jsonlz4"),
		filepath.Join(profileDir, "sessionstore.jsonlz4"),
		filepath.Join(profileDir, "sessionstore-backups", "recovery.baklz4"),
	}
	var src string
	for _, path := range candidates {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() <= maxMozLZ4Size {
			src = path
			break
		}
	}
	if src == "" {
		return nil
	}
	raw, err := os.ReadFile(src)
	if err != nil || len(raw) > maxMozLZ4Size {
		return nil
	}
	decoded, ok := decompressMozLZ4(raw)
	if !ok {
		return nil
	}
	entries := decodeGeckoSessionEntries(decoded)
	var out []geckoSessionCookie
	for _, entry := range entries {
		if !geckoDefaultIsolation(entry) {
			continue
		}
		if entry.Host == "" || entry.Value == nil || !domainMatches(entry.Host, domains) {
			continue
		}
		if entry.Expiry != nil && *entry.Expiry > 0 && !time.Unix(int64(*entry.Expiry), 0).After(now) {
			continue
		}
		out = append(out, geckoSessionCookie{
			host:   entry.Host,
			cookie: newCookie(entry.Host, entry.Name, entry.Path, *entry.Value, time.Time{}, entry.Secure, entry.HTTPOnly),
		})
	}
	return out
}

func decodeGeckoSessionEntries(decoded []byte) []geckoSessionEntry {
	dec := json.NewDecoder(bytes.NewReader(decoded))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil
		}
		if key, _ := keyTok.(string); key == "cookies" {
			var entries []geckoSessionEntry
			if dec.Decode(&entries) != nil {
				return nil
			}
			return entries
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return nil
		}
	}
	return nil
}

func geckoDefaultIsolation(entry geckoSessionEntry) bool {
	if entry.IsPartitioned != nil && *entry.IsPartitioned {
		return false
	}
	for k, v := range entry.OriginAttributes {
		switch k {
		case "userContextId", "privateBrowsingId":
			n, ok := v.(float64)
			if !ok || n != 0 {
				return false
			}
		case "firstPartyDomain", "partitionKey", "geckoViewSessionContextId":
			s, ok := v.(string)
			if !ok || s != "" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (s *Store) readGeckoLocalStorage(root browserRoot, origin, key string) ([]StorageProfile, error) {
	dirs, err := sortedGeckoProfileDirs(root.Dir)
	if err != nil {
		return nil, err
	}
	sanitized := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSuffix(origin, "/"), "://", "+++"), ":", "+"))
	var out []StorageProfile
	var permErr error
	for _, dir := range dirs {
		if !s.matchesProfile(dir, profileMeta{}) {
			continue
		}
		dbPath := filepath.Join(root.Dir, dir, "storage", "default", sanitized, "ls", "data.sqlite")
		val, ok, readErr := readGeckoLSValue(dbPath, key)
		if errors.Is(readErr, os.ErrPermission) {
			permErr = os.ErrPermission
			continue
		}
		if !ok || val == "" {
			continue
		}
		out = append(out, StorageProfile{Value: val})
	}
	return out, permErr
}

func readGeckoLSValue(dbPath, key string) (string, bool, error) {
	db, cleanup, err := openSQLiteCopy(dbPath)
	if err != nil {
		return "", false, err
	}
	defer cleanup()

	var (
		raw             []byte
		compressionType int
		conversionType  int
	)
	if err := db.QueryRow(`SELECT value, compression_type, conversion_type FROM data WHERE key = ?`, key).Scan(&raw, &compressionType, &conversionType); err != nil {
		return "", false, nil
	}
	if compressionType == 1 {
		var ok bool
		raw, ok = decompressSnappy(raw, maxSnappyBlock)
		if !ok {
			return "", false, nil
		}
	}
	if len(raw) == 0 {
		return "", false, nil
	}
	if conversionType == 0 && looksLikeUTF16LE(raw) {
		if s, ok := decodeUTF16LE(raw); ok {
			return s, true, nil
		}
	}
	return string(raw), true, nil
}
