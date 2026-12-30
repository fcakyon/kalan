// Package kalan reads AI subscription limits and subscription API credits.
package kalan

import "time"

// Version is set by the release build.
var Version = "dev"

type Provider string

const (
	Codex       Provider = "codex"
	Claude      Provider = "claude"
	Antigravity Provider = "antigravity"
)

// Window is one provider allowance. Untouched windows may have no reset time.
type Window struct {
	ID               string     `json:"id"`
	Label            string     `json:"label"`
	RemainingPercent float64    `json:"remainingPercent"`
	ResetsAt         *time.Time `json:"resetsAt,omitempty"`
	DurationMinutes  int        `json:"durationMinutes,omitempty"`
}

// EvenPaceRemaining returns the percentage left at a constant rate of use.
func (w Window) EvenPaceRemaining(now time.Time) (float64, bool) {
	if w.ResetsAt == nil {
		return 0, false
	}
	left := w.ResetsAt.Sub(now)
	span := time.Duration(w.DurationMinutes) * time.Minute
	if left <= 0 || left > span {
		return 0, false
	}
	return 100 * float64(left) / float64(span), true
}

// Credits separates the life of an existing grant from the next allocation.
// Provider dates without a time stay calendar dates.
type Credits struct {
	Currency  string    `json:"currency"`
	Remaining float64   `json:"remaining"`
	Granted   float64   `json:"granted"`
	Issued    string    `json:"issued,omitempty"`
	Expires   string    `json:"expires,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
}

// Report keeps each data source available if another one fails.
type Report struct {
	Provider     Provider `json:"provider"`
	Windows      []Window `json:"windows,omitempty"`
	Credits      *Credits `json:"credits,omitempty"`
	Renews       string   `json:"renews,omitempty"` // YYYY-MM-DD or RFC3339. Use DisplayRenewal for calendar display.
	LimitsError  string   `json:"limitsError,omitempty"`
	CreditsError string   `json:"creditsError,omitempty"`
}
