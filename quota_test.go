package kalan

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Reuse the test executable as each provider so the real CLI path runs offline.
func TestMain(m *testing.M) {
	name := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	if name != "codex" && name != "claude" && name != "agy" {
		os.Exit(m.Run())
	}
	in := bufio.NewScanner(os.Stdin)
	expect := func(action string) {
		if !in.Scan() || !strings.Contains(in.Text(), action) {
			os.Exit(2)
		}
	}
	data := os.Getenv("KALAN_TEST_REPLY")
	switch name {
	case "codex":
		expect(`"method":"initialize"`)
		fmt.Println(`{"id":1,"result":{}}`)
		expect(`"method":"initialized"`)
		expect(`"method":"account/rateLimits/read"`)
		fmt.Println(`{"method":"notice"}`)
		fmt.Printf(`{"id":2,"result":%s}`+"\n", data)
	case "claude":
		expect(`"subtype":"initialize"`)
		fmt.Println(`{"type":"control_response","response":{"request_id":"initialize","subtype":"success","response":{}}}`)
		expect(`"subtype":"get_usage"`)
		fmt.Println(`{"type":"system"}`)
		fmt.Printf(`{"type":"control_response","response":{"request_id":"get_usage","subtype":"success","response":%s}}`+"\n", data)
	case "agy":
		if strings.Join(os.Args[1:], " ") != "usage --json" {
			os.Exit(2)
		}
		fmt.Println(data)
	}
	if in.Scan() {
		os.Exit(2)
	}
}

func TestReadLimits(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"codex", "claude", "agy"} {
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		if err := os.Link(exe, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	reset := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		provider Provider
		reply    string
		want     []Window
	}{
		{"weekly primary", Codex, `{"rateLimits":{"primary":{"usedPercent":27,"windowDurationMins":10080,"resetsAt":1893456000}}}`,
			[]Window{{"primary", "Weekly", 73, &reset, 10080}}},
		{"main bucket", Codex, `{"rateLimits":{"limitId":"model","primary":{"usedPercent":41}},"rateLimitsByLimitId":{"codex":{"primary":{"usedPercent":0},"secondary":{"usedPercent":100,"resetsAt":0}}}}`,
			[]Window{{"primary", "Session", 100, nil, 300}, {"secondary", "Weekly", 0, nil, 10080}}},
		{"weekly and model scopes", Claude, `{"rate_limits_available":true,"rate_limits":{"five_hour":null,"seven_day":{"utilization":2.5,"resets_at":"2030-01-01T03:00:00+03:00"},"model_scoped":[{"display_name":"Fable","utilization":100},{"display_name":"New Model","utilization":0},{"display_name":"Hidden"}]}}`,
			[]Window{{"seven_day", "Weekly", 97.5, &reset, 10080}, {"seven_day_fable", "Fable weekly", 0, nil, 10080}, {"seven_day_new_model", "New Model weekly", 100, nil, 10080}}},
		{"separate pools", Antigravity, `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[
			{"buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.42,"reset_time":"2030-01-01T00:00:00Z"},{"id":"gemini-weekly","window":"weekly"}]},
			{"buckets":[{"id":"3p-5h","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"},{"id":"3p-weekly","window":"weekly","remaining_fraction":0}]}
		]}}}`, []Window{{"gemini-5h", "Gemini session", 42, &reset, 300}, {"3p-5h", "Claude/GPT session", 100, nil, 300}, {"3p-weekly", "Claude/GPT weekly", 0, nil, 10080}}},
		{"no usage", Codex, `{"rateLimits":{"primary":{}}}`, nil},
		{"unavailable", Claude, `{"rate_limits_available":false,"rate_limits":{"five_hour":{"utilization":0}}}`, nil},
		{"invalid response", Antigravity, `private message`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KALAN_TEST_REPLY", tc.reply)
			got, err := ReadLimits(t.Context(), tc.provider)
			if (err != nil) != (tc.want == nil) || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, %v, want %+v", got, err, tc.want)
			}
			if err != nil && strings.Contains(err.Error(), "private message") {
				t.Fatal("CLI response leaked")
			}
		})
	}
}

func TestCancelledRead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ReadLimits(ctx, Codex); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}
