package main

import (
	"time"

	"github.com/fcakyon/kalan"
)

func example(p kalan.Provider, now time.Time) kalan.Report {
	r := kalan.Report{Provider: p}
	add := func(id, label string, left float64, minutes int, until time.Duration) {
		end := now.Add(until)
		r.Windows = append(r.Windows, kalan.Window{ID: id, Label: label, RemainingPercent: left, DurationMinutes: minutes, ResetsAt: &end})
	}
	day := func(delta int) string { return now.AddDate(0, 0, delta).Format(time.DateOnly) }
	c := &kalan.Credits{Currency: "USD", CheckedAt: now.Add(-8 * time.Minute)}
	r.Credits = c
	switch p {
	case kalan.Codex:
		add("primary", "Session", 72, 300, 2*time.Hour+16*time.Minute)
		add("secondary", "Weekly", 48, 10080, 4*24*time.Hour+3*time.Hour)
		c.Remaining, c.Granted, c.Issued, c.Expires = 36.50, 50, day(-12), day(18)
		r.Renews = day(18)
	case kalan.Claude:
		add("five_hour", "Session", 38, 300, 58*time.Minute)
		add("seven_day", "Weekly", 64, 10080, 3*24*time.Hour+7*time.Hour)
		add("seven_day_fable", "Fable weekly", 91, 10080, 3*24*time.Hour+7*time.Hour)
		c.Remaining, c.Granted, c.Issued, c.Expires = 84, 100, day(-9), day(21)
		r.Renews = day(22)
	case kalan.Antigravity:
		add("gemini-5h", "Gemini session", 86, 300, 3*time.Hour+32*time.Minute)
		add("gemini-weekly", "Gemini weekly", 55, 10080, 2*24*time.Hour+9*time.Hour)
		add("3p-5h", "Claude/GPT session", 24, 300, 1*time.Hour+6*time.Minute)
		add("3p-weekly", "Claude/GPT weekly", 75, 10080, 2*24*time.Hour+9*time.Hour)
		issued := now.AddDate(0, 0, -19)
		lastDay := time.Date(issued.Year(), issued.Month()+2, 0, 0, 0, 0, 0, time.UTC).Day()
		c.Granted, c.Issued, c.Expires = 25, issued.Format(time.DateOnly), day(346)
		r.Renews = time.Date(issued.Year(), issued.Month()+1, min(issued.Day(), lastDay), 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
	}
	return r
}
