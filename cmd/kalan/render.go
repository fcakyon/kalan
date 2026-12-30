package main

import (
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/fcakyon/kalan"
)

func interval(d time.Duration) string {
	m := max(0, int(math.Ceil(d.Minutes())))
	switch {
	case m >= 1440:
		return fmt.Sprintf("%dd %dh", m/1440, m%1440/60)
	case m >= 60:
		return fmt.Sprintf("%dh %02dm", m/60, m%60)
	case m > 0:
		return fmt.Sprintf("%dm", m)
	default:
		return "now"
	}
}

// The tick marks how much would remain at a constant spending rate.
func meter(left, pace float64, inks []string, muted, reset string) string {
	const width = 18
	fill := int(math.Round(left * width / 100))
	tick := int(math.Round(pace * (width - 1) / 100))
	var bar strings.Builder
	var current string
	for i := 0; i < width; i++ {
		style, char := muted, '─'
		if i < fill {
			style, char = inks[i*len(inks)/fill], '━'
		}
		if i == tick {
			style, char = reset, '│'
		}
		if current != style {
			bar.WriteString(style)
			current = style
		}
		bar.WriteRune(char)
	}
	bar.WriteString(reset)
	return bar.String()
}

func render(out io.Writer, reports []kalan.Report, now time.Time, color bool) {
	styles := map[kalan.Provider]struct {
		name string
		inks []string
	}{
		kalan.Codex:       {"Codex", []string{"\033[38;5;111m"}},
		kalan.Claude:      {"Claude", []string{"\033[38;5;215m"}},
		kalan.Antigravity: {"Antigravity", []string{"\033[38;5;75m", "\033[38;5;75m", "\033[38;5;79m", "\033[38;5;221m", "\033[38;5;203m", "\033[38;5;141m", "\033[38;5;75m", "\033[38;5;75m"}},
	}
	for i, r := range reports {
		if i > 0 {
			fmt.Fprintln(out)
		}
		style := styles[r.Provider]
		inks := []string{""}
		var muted, reset string
		if color {
			inks = style.inks
			muted, reset = "\033[38;5;245m", "\033[0m"
		}
		fmt.Fprintf(out, "%s%s%s\n", inks[0], style.name, reset)
		for _, w := range r.Windows {
			when := ""
			if w.ResetsAt != nil {
				when = "resets " + interval(w.ResetsAt.Sub(now))
			}
			tick, ok := w.EvenPaceRemaining(now)
			if ok {
				when += fmt.Sprintf("  %+.0fpp", w.RemainingPercent-tick)
			} else {
				tick = -100
			}
			fmt.Fprintf(out, "  %-18s  %s  %3.0f%%  %s%s%s\n", w.Label, meter(w.RemainingPercent, tick, inks, muted, reset), w.RemainingPercent, muted, when, reset)
		}
		if r.LimitsError != "" {
			fmt.Fprintln(out, "  "+r.LimitsError)
		}
		if c := r.Credits; c != nil {
			unit := map[string]string{"USD": "$", "EUR": "€", "GBP": "£", "TRY": "₺"}[c.Currency]
			if unit == "" {
				unit = c.Currency + " "
			}
			amount := fmt.Sprintf("%s%.2f / %s%.2f", unit, c.Remaining, unit, c.Granted)
			saved := interval(now.Sub(c.CheckedAt).Truncate(time.Minute))
			if saved != "now" {
				saved += " ago"
			}
			tick, ok := r.CreditPaceRemaining(now)
			if !ok {
				tick = -100
			}
			fmt.Fprintf(out, "  %-18s  %s  %s  %s%s%s\n", "API credits", meter(100*c.Remaining/c.Granted, tick, inks, muted, reset), amount, muted, saved, reset)
			if c.Expires != "" {
				fmt.Fprintf(out, "  %sExpires %s%s\n", muted, c.DisplayExpiry(), reset)
			}
		} else if r.CreditsError == "" {
			fmt.Fprintln(out, "  "+muted+"No active API credits"+reset)
		}
		if r.CreditsError != "" {
			fmt.Fprintln(out, "  "+r.CreditsError)
		}
		if r.Renews != "" {
			label := "Plan renews"
			if r.Provider == kalan.Claude || r.Provider == kalan.Antigravity {
				label = "Next credit"
			}
			fmt.Fprintf(out, "  %s%s %s%s\n", muted, label, r.DisplayRenewal(), reset)
		}
	}
}
