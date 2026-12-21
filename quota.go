package kalan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const (
	sessionMinutes = 5 * 60
	weekMinutes    = 7 * 24 * 60
)

// ReadLimits asks the signed-in provider CLI for quota windows without sending a prompt.
// The process inherits the caller's provider profile environment.
func ReadLimits(ctx context.Context, provider Provider) ([]Window, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	var cmd *exec.Cmd
	var needsInput bool
	var read func(io.Writer, *json.Decoder) ([]Window, error)
	switch provider {
	case Codex:
		cmd = exec.CommandContext(ctx, "codex", "app-server", "--listen", "stdio://")
		read, needsInput = codexLimits, true
	case Claude:
		cmd = exec.CommandContext(ctx, "claude", "--chrome", "-p", "--input-format", "stream-json", "--output-format", "stream-json",
			"--verbose", "--no-session-persistence", "--strict-mcp-config", "--tools", "")
		read, needsInput = claudeLimits, true
	case Antigravity:
		cmd = exec.CommandContext(ctx, "agy", "usage", "--json")
		read = antigravityLimits
	default:
		return nil, fmt.Errorf("unknown provider %q", provider)
	}

	// Keep project settings out of background reads.
	cmd.Dir = os.TempDir()
	var in io.WriteCloser
	if needsInput {
		pipe, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		in = pipe
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		if in != nil {
			in.Close()
		}
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	// A launcher may leave a child holding stdout after the launcher exits.
	stop := context.AfterFunc(ctx, func() { out.Close() })
	defer stop()
	windows, err := read(in, json.NewDecoder(out))
	if in != nil {
		in.Close()
	}
	if err != nil {
		cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// CLI errors and protocol replies may include private account details.
	if err != nil || waitErr != nil || len(windows) == 0 {
		return nil, fmt.Errorf("%s quota unavailable, check CLI sign-in and version", provider)
	}
	return windows, nil
}

func resetTime(s string) *time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || t.Unix() <= 0 {
		return nil
	}
	t = t.UTC()
	return &t
}

func codexLimits(in io.Writer, out *json.Decoder) ([]Window, error) {
	call := func(id, request string, target any) error {
		if _, err := fmt.Fprintln(in, request); err != nil {
			return err
		}
		for {
			var reply struct {
				ID     json.RawMessage
				Result json.RawMessage
			}
			if err := out.Decode(&reply); err != nil {
				return err
			}
			if string(reply.ID) == id {
				return json.Unmarshal(reply.Result, target)
			}
		}
	}
	if err := call("1", fmt.Sprintf(`{"id":1,"method":"initialize","params":{"clientInfo":{"name":"kalan","version":%q}}}`, Version), &struct{}{}); err != nil {
		return nil, err
	}
	type limit struct {
		UsedPercent        *float64
		ResetsAt           int64
		WindowDurationMins int
	}
	type snapshot struct {
		LimitID            string
		PlanType           string
		Primary, Secondary limit
	}
	var response struct {
		RateLimits          snapshot
		RateLimitsByLimitID map[string]snapshot
	}
	if err := call("2", `{"method":"initialized"}
{"id":2,"method":"account/rateLimits/read","params":null}`, &response); err != nil {
		return nil, err
	}
	limits := response.RateLimits
	if main, ok := response.RateLimitsByLimitID["codex"]; ok {
		limits = main
	} else if limits.LimitID != "" && limits.LimitID != "codex" {
		return nil, errors.New("missing codex quota")
	}
	var windows []Window
	for i, item := range []limit{limits.Primary, limits.Secondary} {
		if item.UsedPercent == nil || *item.UsedPercent < 0 {
			continue
		}
		// A primary window can be weekly. Use position only for older CLIs.
		minutes := item.WindowDurationMins
		if minutes <= 0 {
			switch {
			case i == 1:
				minutes = weekMinutes
			case limits.PlanType == "go" || limits.PlanType == "free":
				minutes = 30 * 24 * 60
			default:
				minutes = sessionMinutes
			}
		}
		label := "Session"
		if minutes >= 30*24*60 {
			label = "Monthly"
		} else if minutes >= weekMinutes {
			label = "Weekly"
		}
		w := Window{ID: []string{"primary", "secondary"}[i], Label: label, DurationMinutes: minutes,
			RemainingPercent: max(0, 100-*item.UsedPercent)}
		if item.ResetsAt > 0 {
			t := time.Unix(item.ResetsAt, 0).UTC()
			w.ResetsAt = &t
		}
		windows = append(windows, w)
	}
	return windows, nil
}

var modelSeparator = regexp.MustCompile("[^a-z0-9]+")

func claudeLimits(in io.Writer, out *json.Decoder) ([]Window, error) {
	type limit struct {
		DisplayName string `json:"display_name"`
		Utilization *float64
		ResetsAt    string `json:"resets_at"`
	}
	var usage struct {
		Available bool `json:"rate_limits_available"`
		Limits    struct {
			Session limit   `json:"five_hour"`
			Weekly  limit   `json:"seven_day"`
			Models  []limit `json:"model_scoped"`
		} `json:"rate_limits"`
	}
	for _, action := range []string{"initialize", "get_usage"} {
		if _, err := fmt.Fprintf(in, `{"type":"control_request","request_id":%q,"request":{"subtype":%q}}`+"\n", action, action); err != nil {
			return nil, err
		}
		for {
			var msg struct {
				Type     string
				Response struct {
					ID       string `json:"request_id"`
					Subtype  string
					Response json.RawMessage
				}
			}
			if err := out.Decode(&msg); err != nil {
				return nil, err
			}
			if msg.Type != "control_response" || msg.Response.ID != action {
				continue
			}
			if msg.Response.Subtype != "success" {
				return nil, errors.New("control request failed")
			}
			if action == "get_usage" {
				if err := json.Unmarshal(msg.Response.Response, &usage); err != nil {
					return nil, err
				}
			}
			break
		}
	}
	if !usage.Available {
		return nil, errors.New("missing claude quota")
	}
	var windows []Window
	add := func(item limit, id, label string, minutes int) {
		if item.Utilization != nil && *item.Utilization >= 0 {
			windows = append(windows, Window{ID: id, Label: label, RemainingPercent: max(0, 100-*item.Utilization),
				ResetsAt: resetTime(item.ResetsAt), DurationMinutes: minutes})
		}
	}
	add(usage.Limits.Session, "five_hour", "Session", sessionMinutes)
	add(usage.Limits.Weekly, "seven_day", "Weekly", weekMinutes)
	for _, item := range usage.Limits.Models {
		name := strings.TrimSpace(item.DisplayName)
		key := strings.Trim(modelSeparator.ReplaceAllString(strings.ToLower(name), "_"), "_")
		if key != "" {
			add(item, "seven_day_"+key, name+" weekly", weekMinutes)
		}
	}
	return windows, nil
}

func antigravityLimits(_ io.Writer, out *json.Decoder) ([]Window, error) {
	var response struct {
		Status  string
		Command struct {
			Name string
			Data struct {
				Groups []struct {
					Name    string
					Buckets []struct {
						ID, Window string
						Remaining  *float64 `json:"remaining_fraction"`
						Reset      string   `json:"reset_time"`
					}
				}
			}
		}
	}
	if err := out.Decode(&response); err != nil {
		return nil, err
	}
	if response.Status != "SUCCESS" || response.Command.Name != "usage" {
		return nil, errors.New("missing antigravity quota")
	}
	var windows []Window
	for _, group := range response.Command.Data.Groups {
		for _, b := range group.Buckets {
			if b.ID == "" || b.Remaining == nil || *b.Remaining < 0 || *b.Remaining > 1 {
				continue
			}
			name := group.Name
			switch {
			case strings.HasPrefix(b.ID, "gemini-"):
				name = "Gemini"
			case strings.HasPrefix(b.ID, "3p-"):
				name = "Claude/GPT"
			}
			w := Window{ID: b.ID, RemainingPercent: 100 * *b.Remaining, ResetsAt: resetTime(b.Reset)}
			switch b.Window {
			case "weekly":
				w.Label, w.DurationMinutes = name+" weekly", weekMinutes
			case "5h":
				w.Label, w.DurationMinutes = name+" session", sessionMinutes
			default:
				w.Label = strings.TrimSpace(name + " " + b.Window)
			}
			windows = append(windows, w)
		}
	}
	return windows, nil
}
