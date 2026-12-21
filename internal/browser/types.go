package browser

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrAccessDenied marks failures caused by OS privacy or keychain controls.
var ErrAccessDenied = errors.New("browser data access denied")

// AccessError summarizes browsers whose data could not be read due to permissions.
type AccessError struct {
	Files    []string
	Keychain []string
}

func addUnique(dst *[]string, name string) {
	if !slices.Contains(*dst, name) {
		*dst = append(*dst, name)
	}
}

func (e *AccessError) any() bool {
	return e != nil && (len(e.Files) > 0 || len(e.Keychain) > 0)
}

func (e *AccessError) Error() string {
	var parts []string
	if len(e.Files) > 0 {
		parts = append(parts, "file access denied for "+strings.Join(e.Files, ", "))
	}
	if len(e.Keychain) > 0 {
		parts = append(parts, "keychain access denied for "+strings.Join(e.Keychain, ", "))
	}
	if len(parts) == 0 {
		return ErrAccessDenied.Error()
	}
	return "browser access denied (" + strings.Join(parts, "; ") + ")"
}

func (e *AccessError) Unwrap() error {
	return ErrAccessDenied
}

// Cookie is a normalized browser cookie record.
type Cookie struct {
	Domain   string
	HostOnly bool
	Name     string
	Path     string
	Value    string
	Expires  time.Time
	Secure   bool
	HTTPOnly bool
}

// CookieProfile holds cookies merged from one browser profile or container.
type CookieProfile struct {
	Cookies []Cookie
}

// StorageProfile holds one origin/key value from a browser profile.
type StorageProfile struct {
	Value string
}

type browserEngine int

const (
	engineWebKit browserEngine = iota
	engineChromium
	engineGecko
)

type safeStorageLabel struct {
	Service string
	Account string
}

type browserSpec struct {
	ID      string
	Name    string
	Engine  browserEngine
	RelPath string
	Labels  []safeStorageLabel
	AppName string
}

type browserRoot struct {
	Spec browserSpec
	Dir  string
}

type cachedKey struct {
	key       []byte
	err       error
	expiresAt time.Time
}

type keyFlight struct {
	done chan struct{}
	res  cachedKey
}

type keyCache struct {
	mu      sync.Mutex
	entries map[string]cachedKey
	flights map[string]*keyFlight
}

func newKeyCache() *keyCache {
	return &keyCache{
		entries: make(map[string]cachedKey),
		flights: make(map[string]*keyFlight),
	}
}

func (c *keyCache) get(ctx context.Context, cacheKey string, load func(context.Context) ([]byte, error)) ([]byte, error) {
	now := time.Now()
	c.mu.Lock()
	if res, ok := c.entries[cacheKey]; ok && (res.expiresAt.IsZero() || now.Before(res.expiresAt)) {
		c.mu.Unlock()
		return res.key, res.err
	}
	if flight, ok := c.flights[cacheKey]; ok {
		c.mu.Unlock()
		select {
		case <-flight.done:
			return flight.res.key, flight.res.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	flight := &keyFlight{done: make(chan struct{})}
	c.flights[cacheKey] = flight
	c.mu.Unlock()

	key, err := load(context.WithoutCancel(ctx))
	res := cachedKey{key: key, err: err}
	if errors.Is(err, ErrAccessDenied) {
		// Short TTL prevents duplicate prompts in one run while letting long-lived callers recover.
		res.expiresAt = time.Now().Add(10 * time.Second)
	}

	c.mu.Lock()
	// Cache unlocked keys permanently and denials briefly. Skip cancellations and transient errors.
	if err == nil || errors.Is(err, ErrAccessDenied) {
		c.entries[cacheKey] = res
	}
	delete(c.flights, cacheKey)
	flight.res = res
	close(flight.done)
	c.mu.Unlock()
	return key, err
}

var defaultKeyCache = newKeyCache()

// Store discovers and reads local browser cookie and storage stores.
type Store struct {
	profileFilter string
	homeDirs      []string
	now           func() time.Time
	keys          *keyCache
	keyProvider   func(context.Context, browserRoot) ([]byte, error)
}

// NewStore returns a Store using the current user's browser directories.
// An empty or "default" profile scans every discovered browser profile.
func NewStore(profile string) *Store {
	return &Store{
		profileFilter: strings.TrimSpace(profile),
		now:           time.Now,
		keys:          defaultKeyCache,
	}
}

func (s *Store) homes() []string {
	if len(s.homeDirs) > 0 {
		return s.homeDirs
	}
	return defaultHomeDirs()
}

func (s *Store) fetchKey(ctx context.Context, root browserRoot, cacheID string, load func(context.Context) ([]byte, error)) ([]byte, error) {
	if s.keyProvider != nil {
		return s.keyProvider(ctx, root)
	}
	return s.keys.get(ctx, cacheID, load)
}

func (s *Store) filterAll() bool {
	return s.profileFilter == "" || strings.EqualFold(s.profileFilter, "default")
}

func (s *Store) matchesProfile(dirName string, meta profileMeta) bool {
	if s.filterAll() {
		return true
	}
	target := strings.ToLower(s.profileFilter)
	for _, candidate := range []string{dirName, meta.Name, meta.GivenName, meta.UserName} {
		if candidate != "" && strings.ToLower(candidate) == target {
			return true
		}
	}
	return false
}

// CookieProfiles returns browser profiles matching domains and containing every
// non-empty cookie named in requiredCookies.
func (s *Store) CookieProfiles(ctx context.Context, domains, requiredCookies []string) ([]CookieProfile, error) {
	now := s.now()
	var profiles []CookieProfile
	access := &AccessError{}
	skipChromium := false

	for _, root := range platformRoots(s.homes(), s.homeDirs != nil) {
		if ctx.Err() != nil {
			return profiles, ctx.Err()
		}
		switch root.Spec.Engine {
		case engineWebKit:
			if !s.filterAll() && !strings.EqualFold(s.profileFilter, "safari") {
				continue
			}
			found, err := s.readSafariProfiles(domains, now)
			recordAccessError(access, root.Spec.Name, err)
			profiles = append(profiles, filterCookieProfiles(found, requiredCookies, now)...)
		case engineChromium:
			if skipChromium {
				continue
			}
			found, err := s.readChromiumCookieProfiles(ctx, root, domains, requiredCookies, now)
			if errors.Is(err, ErrAccessDenied) {
				skipChromium = true
			}
			recordAccessError(access, root.Spec.Name, err)
			profiles = append(profiles, filterCookieProfiles(found, requiredCookies, now)...)
		case engineGecko:
			found, err := s.readGeckoCookieProfiles(root, domains, now)
			recordAccessError(access, root.Spec.Name, err)
			profiles = append(profiles, filterCookieProfiles(found, requiredCookies, now)...)
		}
	}
	if ctx.Err() != nil {
		return profiles, ctx.Err()
	}
	if access.any() {
		return profiles, access
	}
	return profiles, nil
}

// LocalStorage returns non-empty values for origin and key across browser profiles.
func (s *Store) LocalStorage(ctx context.Context, origin, key string) ([]StorageProfile, error) {
	var profiles []StorageProfile
	access := &AccessError{}

	for _, root := range platformRoots(s.homes(), s.homeDirs != nil) {
		if ctx.Err() != nil {
			return profiles, ctx.Err()
		}
		switch root.Spec.Engine {
		case engineChromium:
			found, err := s.readChromiumLocalStorage(root, origin, key)
			recordAccessError(access, root.Spec.Name, err)
			profiles = append(profiles, found...)
		case engineGecko:
			found, err := s.readGeckoLocalStorage(root, origin, key)
			recordAccessError(access, root.Spec.Name, err)
			profiles = append(profiles, found...)
		}
	}
	if ctx.Err() != nil {
		return profiles, ctx.Err()
	}
	if access.any() {
		return profiles, access
	}
	return profiles, nil
}

func recordAccessError(access *AccessError, browser string, err error) {
	if errors.Is(err, ErrAccessDenied) {
		addUnique(&access.Keychain, browser)
	}
	if errors.Is(err, os.ErrPermission) {
		addUnique(&access.Files, browser)
	}
}

func filterCookieProfiles(profiles []CookieProfile, required []string, now time.Time) []CookieProfile {
	var out []CookieProfile
	for _, p := range profiles {
		if len(p.Cookies) == 0 {
			continue
		}
		if len(required) > 0 && !hasRequiredCookies(p.Cookies, required, now) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func hasRequiredCookies(cookies []Cookie, required []string, now time.Time) bool {
	present := make(map[string]bool, len(required))
	for _, c := range cookies {
		if c.Value == "" || (!c.Expires.IsZero() && !c.Expires.After(now)) {
			continue
		}
		if slices.Contains(required, c.Name) {
			present[c.Name] = true
		}
	}
	for _, name := range required {
		if !present[name] {
			return false
		}
	}
	return true
}

func normalizeDomain(raw string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), ".")
}

func newCookie(rawHost, name, path, value string, expires time.Time, secure, httpOnly bool) Cookie {
	trimmed := strings.TrimSpace(rawHost)
	if path == "" {
		path = "/"
	}
	return Cookie{
		Domain:   strings.TrimPrefix(trimmed, "."),
		HostOnly: !strings.HasPrefix(trimmed, "."),
		Name:     name,
		Path:     path,
		Value:    value,
		Expires:  expires,
		Secure:   secure,
		HTTPOnly: httpOnly,
	}
}

// Header selects and formats cookies matching rawURL per RFC 6265.
func Header(cookies []Cookie, rawURL string, now time.Time) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return ""
	}
	reqPath := u.EscapedPath()
	if reqPath == "" {
		reqPath = "/"
	}

	type match struct {
		cookie Cookie
		domain string
		path   string
	}
	var matched []match
	for _, c := range cookies {
		if c.Name == "" || hasHeaderUnsafe(c.Name, "=;") || hasHeaderUnsafe(c.Value, ";") {
			continue
		}
		if !c.Expires.IsZero() && !c.Expires.After(now) {
			continue
		}
		if c.Secure && !strings.EqualFold(u.Scheme, "https") {
			continue
		}
		domain := normalizeDomain(c.Domain)
		if domain == "" {
			continue
		}
		if c.HostOnly {
			if host != domain {
				continue
			}
		} else if !hostMatchesDomain(host, domain) {
			continue
		}
		cPath := c.Path
		if cPath == "" || !strings.HasPrefix(cPath, "/") {
			cPath = "/"
		}
		if !pathMatches(reqPath, cPath) {
			continue
		}
		matched = append(matched, match{cookie: c, domain: domain, path: cPath})
	}
	if len(matched) == 0 {
		return ""
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if len(matched[i].path) != len(matched[j].path) {
			return len(matched[i].path) > len(matched[j].path)
		}
		if len(matched[i].domain) != len(matched[j].domain) {
			return len(matched[i].domain) > len(matched[j].domain)
		}
		return matched[i].cookie.Name < matched[j].cookie.Name
	})
	parts := make([]string, len(matched))
	for i, m := range matched {
		parts[i] = m.cookie.Name + "=" + m.cookie.Value
	}
	return strings.Join(parts, "; ")
}

func pathMatches(reqPath, cookiePath string) bool {
	if reqPath == cookiePath {
		return true
	}
	if !strings.HasPrefix(reqPath, cookiePath) {
		return false
	}
	return strings.HasSuffix(cookiePath, "/") || reqPath[len(cookiePath)] == '/'
}

func hasHeaderUnsafe(s, extra string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return r < 0x20 || r == 0x7f || strings.ContainsRune(extra, r)
	})
}

func hostMatchesDomain(host, domain string) bool {
	return host == domain || (len(host) > len(domain) && host[len(host)-len(domain)-1] == '.' && strings.HasSuffix(host, domain))
}

func domainMatches(cookieDomain string, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}
	host := normalizeDomain(cookieDomain)
	for _, raw := range patterns {
		if needle := normalizeDomain(raw); needle != "" && hostMatchesDomain(host, needle) {
			return true
		}
	}
	return false
}

func uniqueStrings(values []string) []string {
	var out []string
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func isChromiumProfileDir(name string) bool {
	return name == "Default" || strings.HasPrefix(name, "Profile ") || strings.HasPrefix(name, "user-")
}

func sortedChromiumProfileDirs(rootDir string) ([]string, error) {
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || !isChromiumProfileDir(e.Name()) {
			continue
		}
		dirs = append(dirs, e.Name())
	}
	sort.Slice(dirs, func(i, j int) bool {
		if dirs[i] == "Default" {
			return true
		}
		if dirs[j] == "Default" {
			return false
		}
		return dirs[i] < dirs[j]
	})
	return dirs, nil
}

func sortedGeckoProfileDirs(profilesDir string) ([]string, error) {
	entries, err := os.ReadDir(profilesDir)
	if err != nil {
		return nil, err
	}
	rank := func(name string) int {
		lower := strings.ToLower(name)
		if strings.Contains(lower, "default-release") {
			return 0
		}
		if strings.Contains(lower, "default") {
			return 1
		}
		return 2
	}
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dirs = append(dirs, e.Name())
	}
	sort.Slice(dirs, func(i, j int) bool {
		ri, rj := rank(dirs[i]), rank(dirs[j])
		if ri != rj {
			return ri < rj
		}
		return strings.ToLower(dirs[i]) < strings.ToLower(dirs[j])
	})
	return dirs, nil
}

func copySQLite(srcPath string) (string, string, error) {
	src, err := os.Open(srcPath)
	if err != nil {
		return "", "", err
	}
	defer src.Close()
	tmpDir, err := os.MkdirTemp("", "kalan-db-*")
	if err != nil {
		return "", "", err
	}
	dstPath := filepath.Join(tmpDir, filepath.Base(srcPath))
	if err := streamCopy(src, dstPath); err != nil {
		os.RemoveAll(tmpDir)
		return "", "", err
	}
	wal, err := os.Open(srcPath + "-wal")
	if err == nil {
		copyErr := streamCopy(wal, dstPath+"-wal")
		wal.Close()
		if copyErr != nil {
			os.RemoveAll(tmpDir)
			return "", "", copyErr
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		os.RemoveAll(tmpDir)
		return "", "", err
	}
	return tmpDir, dstPath, nil
}

func streamCopy(src *os.File, dstPath string) error {
	dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, copyErr := dst.ReadFrom(src)
	if closeErr := dst.Close(); copyErr != nil {
		return copyErr
	} else {
		return closeErr
	}
}
