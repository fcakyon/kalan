package kalan

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// Observation contains either a balance from the billing page or a separately
// reported renewal. A missing balance must never become a zero.
type Observation struct {
	Profile   string   `json:"profile"`
	Provider  Provider `json:"provider"`
	Currency  string   `json:"currency,omitempty"`
	Remaining *float64 `json:"remaining,omitempty"`
	Granted   float64  `json:"granted,omitempty"`
	Issued    string   `json:"issued,omitempty"`
	Expires   string   `json:"expires,omitempty"`
	Renews    string   `json:"renews,omitempty"`
}

var profileName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)
var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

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

// Save records a user-selected billing page in the local profile. Separate
// files let the two pages update in any order without overwriting each other.
func Save(o Observation) error {
	dir, err := creditDir(o.Profile, o.Provider)
	if err != nil {
		return err
	}
	for _, d := range []string{o.Issued, o.Expires, o.Renews} {
		if d != "" {
			if _, err := date(d); err != nil {
				return fmt.Errorf("invalid billing date: %w", err)
			}
		}
	}
	name := "renewal.json"
	var data any = o.Renews
	if o.Remaining != nil {
		if o.Renews != "" {
			return errors.New("save grants and renewals separately")
		}
		if !currencyCode.MatchString(o.Currency) || *o.Remaining < 0 || o.Granted <= 0 || *o.Remaining > o.Granted {
			return errors.New("invalid grant amount or currency")
		}
		name = "grant.json"
		data = Credits{Currency: o.Currency, Remaining: *o.Remaining, Granted: o.Granted, Issued: o.Issued, Expires: o.Expires, CheckedAt: time.Now().UTC()}
	} else if o.Renews == "" {
		return errors.New("no credit balance or renewal date")
	}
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

// CreditPaceRemaining uses the lifetime of a dated grant. Google's annual
// benefit period does not describe the monthly spending window.
func (r Report) CreditPaceRemaining(now time.Time) (float64, bool) {
	c := r.Credits
	if c == nil || r.Provider == Antigravity {
		return 0, false
	}
	start, err := date(c.Issued)
	if err != nil || now.Before(start) {
		return 0, false
	}
	end, err := c.expiration()
	if err != nil || !now.Before(end) {
		return 0, false
	}
	return 100 * float64(end.Sub(now)) / float64(end.Sub(start)), true
}

// ReadCredits loads the latest observation and drops dates that have passed.
// A date-only expiration is valid through that day in the user's time zone.
func ReadCredits(profile string, provider Provider, now time.Time) (*Credits, string, error) {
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
	var grant *Credits
	var renewal string
	grantErr := read("grant.json", &grant)
	renewalErr := read("renewal.json", &renewal)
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
	return grant, renewal, errors.Join(grantErr, renewalErr)
}
