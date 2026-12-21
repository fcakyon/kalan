package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/fcakyon/kalan"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	asJSON := flag.Bool("json", false, "write machine-readable reports")
	demo := flag.Bool("demo", false, "show sample data offline")
	profile := flag.String("profile", "default", "browser profile filter or local cache name (CLI logins are inherited)")
	creditsOnly := flag.Bool("credits", false, "read subscription API credits without calling provider CLIs")
	refresh := flag.Bool("refresh", false, "bypass cached credits and read browsers now")
	showVersion := flag.Bool("version", false, "print the version")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: kalan [options] [codex|claude|antigravity]")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVersion {
		fmt.Println("kalan", kalan.Version)
		return nil
	}
	providers := []kalan.Provider{kalan.Codex, kalan.Claude, kalan.Antigravity}
	if flag.NArg() > 0 {
		p := kalan.Provider(flag.Arg(0))
		if flag.NArg() != 1 || !slices.Contains(providers, p) {
			return errors.New("expected codex, claude or antigravity")
		}
		providers = []kalan.Provider{p}
	}
	now := time.Now()
	reports := make([]kalan.Report, len(providers))
	var group sync.WaitGroup
	for i, p := range providers {
		group.Add(1)
		go func() {
			defer group.Done()
			r := &reports[i]
			r.Provider = p
			if *demo {
				*r = example(p, now)
				if *creditsOnly {
					r.Windows = nil
				}
				return
			}
			var err error
			if *refresh {
				r.Credits, r.Renews, err = kalan.RefreshCredits(ctx, *profile, p, now)
			} else {
				r.Credits, r.Renews, err = kalan.ReadCredits(ctx, *profile, p, now)
			}
			if err != nil {
				r.CreditsError = err.Error()
			}
			if !*creditsOnly {
				r.Windows, err = kalan.ReadLimits(ctx, p)
				if err != nil {
					r.LimitsError = err.Error()
				}
			}
		}()
	}
	group.Wait()
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(reports)
	}
	info, err := os.Stdout.Stat()
	color := err == nil && info.Mode()&os.ModeCharDevice != 0 && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	render(os.Stdout, reports, time.Now(), color)
	return nil
}
