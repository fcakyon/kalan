package kalan

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/fcakyon/kalan/internal/browser"
)

const (
	creditsCacheTTL = 5 * time.Minute
	creditsErrorTTL = 1 * time.Minute
)

var profileName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)
var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

type syncMeta struct {
	CheckedAt time.Time `json:"checkedAt"`
	OK        bool      `json:"ok"`
	Error     string    `json:"error,omitempty"`
}

func creditDir(profile string, provider Provider) (string, error) {
	if !profileName.MatchString(profile) {
		return "", errors.New("use a profile of 1-40 lowercase letters, digits, underscores or hyphens starting with a letter or digit")
	}
	switch provider {
	case Codex, Claude, Antigravity:
	default:
		return "", errors.New("unknown provider")
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "kalan", profile, string(provider)), nil
}

func date(value string) (time.Time, error) {
	if len(value) == len(time.DateOnly) {
		return time.ParseInLocation(time.DateOnly, value, time.Local)
	}
	return time.Parse(time.RFC3339, value)
}

func writeJSON(dir, name string, data any) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".update-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(data)
	if closeErr := f.Close(); err != nil {
		return err
	} else if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

func (c Credits) expiration() (time.Time, error) {
	end, err := date(c.Expires)
	if len(c.Expires) == len(time.DateOnly) {
		end = end.AddDate(0, 0, 1)
	}
	return end, err
}

// DisplayExpiry formats a credit expiration timestamp as a calendar date.
func (c Credits) DisplayExpiry() string {
	return formatCalendarDate(c.Expires)
}

// DisplayRenewal formats a renewal timestamp as a calendar date.
func (r Report) DisplayRenewal() string {
	return formatCalendarDate(r.Renews)
}

func formatCalendarDate(raw string) string {
	if len(raw) == len(time.DateOnly) {
		return raw
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return raw
	}
	return formatCalendarTime(t)
}

func formatCalendarTime(t time.Time) string {
	u := t.UTC()
	if u.Hour() == 0 && u.Minute() == 0 && u.Second() == 0 {
		return u.Format(time.DateOnly)
	}
	return t.In(time.Local).Format(time.DateOnly)
}

func clampedMonth(base time.Time, deltaMonths int) time.Time {
	first := time.Date(base.Year(), base.Month()+time.Month(deltaMonths), 1, 0, 0, 0, 0, time.UTC)
	lastDay := time.Date(first.Year(), first.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	return time.Date(first.Year(), first.Month(), min(base.Day(), lastDay), base.Hour(), base.Minute(), base.Second(), base.Nanosecond(), base.Location())
}

func monthlyCycle(base, now time.Time) (time.Time, time.Time) {
	nowInLoc := now.In(base.Location())
	delta := (nowInLoc.Year()-base.Year())*12 + int(nowInLoc.Month()-base.Month())
	cand := clampedMonth(base, delta)
	if now.Before(cand) {
		return clampedMonth(base, delta-1), cand
	}
	return cand, clampedMonth(base, delta+1)
}

type creditWindow struct {
	start    time.Time
	end      time.Time
	dateOnly bool
	capped   bool
}

func creditCycle(provider Provider, c *Credits, now time.Time) (creditWindow, bool) {
	if c == nil {
		return creditWindow{}, false
	}
	start, startErr := date(c.Issued)
	expEnd, endErr := c.expiration()
	if (c.Issued != "" && startErr != nil) || (c.Expires != "" && endErr != nil) {
		return creditWindow{}, false
	}
	if provider != Antigravity || (startErr == nil && endErr == nil && expEnd.Sub(start) <= 45*24*time.Hour) {
		if startErr != nil || endErr != nil || now.Before(start) || !now.Before(expEnd) {
			return creditWindow{}, false
		}
		return creditWindow{start: start, end: expEnd, dateOnly: len(c.Expires) == len(time.DateOnly)}, true
	}
	if (startErr == nil && now.Before(start)) || (endErr == nil && !now.Before(expEnd)) {
		return creditWindow{}, false
	}
	anchor := start
	dateOnly := len(c.Issued) == len(time.DateOnly)
	if startErr != nil {
		if endErr != nil {
			return creditWindow{}, false
		}
		// Anchor date-only expiry on the exclusive end day so the last valid day does not wrap.
		anchor = expEnd
		dateOnly = len(c.Expires) == len(time.DateOnly)
	}
	start, end := monthlyCycle(anchor, now)
	capped := false
	if endErr == nil && end.After(expEnd) {
		end = expEnd
		capped = true
	}
	if !now.Before(end) || !start.Before(end) {
		return creditWindow{}, false
	}
	return creditWindow{start: start, end: end, dateOnly: dateOnly, capped: capped}, true
}

func antigravityRenewal(c *Credits, now time.Time) string {
	w, ok := creditCycle(Antigravity, c, now)
	if !ok || w.capped {
		return ""
	}
	if w.dateOnly {
		return w.end.Format(time.DateOnly)
	}
	return w.end.UTC().Format(time.RFC3339)
}

// CreditPaceRemaining uses the lifetime of a dated grant. Google annual
// benefits pace across the monthly cycle anchored on the grant anniversary.
func (r Report) CreditPaceRemaining(now time.Time) (float64, bool) {
	w, ok := creditCycle(r.Provider, r.Credits, now)
	if !ok {
		return 0, false
	}
	return 100 * float64(w.end.Sub(now)) / float64(w.end.Sub(w.start)), true
}

// ReadCredits returns cached API credits when fresh, otherwise refreshes from local browser sessions.
func ReadCredits(ctx context.Context, profile string, provider Provider, now time.Time) (*Credits, string, error) {
	return readCreditsWith(ctx, profile, provider, now, false, newDefaultFetcher(profile).fetch)
}

// RefreshCredits bypasses the local cache and reads subscription API credits from local browser sessions.
func RefreshCredits(ctx context.Context, profile string, provider Provider, now time.Time) (*Credits, string, error) {
	return readCreditsWith(ctx, profile, provider, now, true, newDefaultFetcher(profile).fetch)
}

func readCreditsWith(
	ctx context.Context,
	profile string,
	provider Provider,
	now time.Time,
	force bool,
	fetch func(context.Context, Provider, time.Time) (*Credits, string, bool, error),
) (*Credits, string, error) {
	dir, err := creditDir(profile, provider)
	if err != nil {
		return nil, "", err
	}
	read := func(name string, dest any) error {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		return json.Unmarshal(b, dest)
	}
	var (
		grant      *Credits
		renewal    string
		renewalErr error
		meta       *syncMeta
	)
	grantErr := read("grant.json", &grant)
	if provider != Antigravity {
		renewalErr = read("renewal.json", &renewal)
	}
	_ = read("meta.json", &meta)
	if grantErr != nil {
		grant = nil
	}
	if renewalErr != nil {
		renewal = ""
	}
	if grant != nil && grant.Expires != "" {
		var end time.Time
		end, grantErr = grant.expiration()
		if grantErr != nil || !now.Before(end) {
			grant = nil
		}
	}
	if renewal != "" {
		var when time.Time
		when, renewalErr = date(renewal)
		if renewalErr != nil {
			renewal = ""
		} else if !now.Before(when) && (len(renewal) != len(time.DateOnly) || now.In(time.Local).Format(time.DateOnly) != renewal) {
			if provider == Claude && grant != nil && grant.CheckedAt.Before(when) {
				grant = nil
			}
			renewal = ""
		}
	}
	cachedRenewal := func() string {
		if provider == Antigravity {
			return antigravityRenewal(grant, now)
		}
		return renewal
	}
	if !force && meta != nil && !meta.CheckedAt.IsZero() {
		age := now.Sub(meta.CheckedAt)
		if meta.OK && age >= 0 && age < creditsCacheTTL {
			return grant, cachedRenewal(), errors.Join(grantErr, renewalErr)
		}
		if !meta.OK && age >= 0 && age < creditsErrorTTL && meta.Error != "" {
			return grant, cachedRenewal(), errors.Join(grantErr, renewalErr, errors.New(meta.Error))
		}
	}
	if err := ctx.Err(); err != nil {
		return grant, cachedRenewal(), err
	}
	newGrant, newRenewal, renewalOK, fetchErr := fetch(ctx, provider, now)
	if fetchErr != nil {
		// Never persist OS privacy/keychain denials or cancellations so the next run retries immediately.
		if ctx.Err() == nil && !errors.Is(fetchErr, browser.ErrAccessDenied) && !errors.Is(fetchErr, context.Canceled) && !errors.Is(fetchErr, context.DeadlineExceeded) {
			_ = writeJSON(dir, "meta.json", syncMeta{CheckedAt: now.UTC(), OK: false, Error: fetchErr.Error()})
		}
		return grant, cachedRenewal(), fetchErr
	}
	if provider == Antigravity {
		renewal = antigravityRenewal(newGrant, now)
	}
	if newGrant != nil {
		if err := writeJSON(dir, "grant.json", newGrant); err != nil {
			return newGrant, renewal, err
		}
	} else if err := os.Remove(filepath.Join(dir, "grant.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, renewal, err
	}
	if provider != Antigravity && renewalOK {
		if newRenewal != "" {
			if err := writeJSON(dir, "renewal.json", newRenewal); err != nil {
				return newGrant, newRenewal, err
			}
			renewal = newRenewal
		} else if err := os.Remove(filepath.Join(dir, "renewal.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return newGrant, "", err
		} else {
			renewal = ""
		}
	}
	_ = writeJSON(dir, "meta.json", syncMeta{CheckedAt: now.UTC(), OK: true})
	return newGrant, renewal, nil
}
