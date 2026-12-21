package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fcakyon/kalan"
)

func TestCreditSnapshots(t *testing.T) {
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(key, t.TempDir())
	}
	now := time.Now()
	expiry := now.Add(time.Hour).Truncate(time.Second)
	renewal := now.AddDate(0, 0, 2).Format(time.DateOnly)
	send := func(fields string, want bool) {
		t.Helper()
		message := []byte(`{"provider":"claude","profile":"work",` + fields + `}`)
		var in, out bytes.Buffer
		binary.Write(&in, binary.NativeEndian, uint32(len(message)))
		in.Write(message)
		if err := native(&in, &out); err != nil {
			t.Fatal(err)
		}
		var reply struct{ OK bool }
		var size uint32
		if binary.Read(&out, binary.NativeEndian, &size) != nil || int(size) != out.Len() || json.Unmarshal(out.Bytes(), &reply) != nil || reply.OK != want {
			t.Fatalf("unexpected native reply: %s", out.String())
		}
	}
	send(fmt.Sprintf(`"renews":%q`, renewal), true)
	send(fmt.Sprintf(`"currency":"USD","remaining":0,"granted":30,"expires":%q`, expiry.Format(time.RFC3339)), true)
	send(`"currency":"USD","granted":30`, false)
	send(`"currency":"USD","remaining":31,"granted":30`, false)
	c, r, err := kalan.ReadCredits("work", kalan.Claude, now)
	if err != nil || c == nil || c.Remaining != 0 || c.CheckedAt.IsZero() || r != renewal {
		t.Fatalf("lost snapshot: %+v %s %v", c, r, err)
	}
	c, r, err = kalan.ReadCredits("work", kalan.Claude, expiry)
	if err != nil || c != nil || r != renewal {
		t.Fatalf("expiry affected renewal: %+v %s %v", c, r, err)
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "kalan", "work", "claude", "grant.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	c, r, err = kalan.ReadCredits("work", kalan.Claude, now)
	if err == nil || c != nil || r != renewal {
		t.Fatalf("corrupt grant affected renewal: %+v %s %v", c, r, err)
	}
	c, r, err = kalan.ReadCredits("default", kalan.Claude, now)
	if err != nil || c != nil || r != "" {
		t.Fatal("billing snapshot crossed profiles")
	}
}

func TestGrantPace(t *testing.T) {
	now := time.Date(2028, 1, 16, 12, 0, 0, 0, time.Local)
	r := kalan.Report{Provider: kalan.Codex, Credits: &kalan.Credits{Issued: "2028-01-01", Expires: "2028-01-31"}}
	if left, ok := r.CreditPaceRemaining(now); !ok || left != 50 {
		t.Fatalf("expected midway through grant, got %v %v", left, ok)
	}
	r.Provider = kalan.Antigravity
	if _, ok := r.CreditPaceRemaining(now); ok {
		t.Fatal("Google benefit period is not a monthly grant window")
	}
}
