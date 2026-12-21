package main

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"

	"github.com/fcakyon/kalan"
)

const hostName = "com.fcakyon.kalan"

var extensionID = regexp.MustCompile(`^[a-p]{32}$`)

// Install a per-user Chrome native host scoped to the unpacked extension.
func connect(id string) error {
	if !extensionID.MatchString(id) {
		return errors.New("expected the 32-letter ID shown in chrome://extensions")
	}
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	switch runtime.GOOS {
	case "darwin":
		dir = filepath.Join(dir, "Google", "Chrome", "NativeMessagingHosts")
	case "linux":
		dir = filepath.Join(dir, "google-chrome", "NativeMessagingHosts")
	case "windows":
		dir = filepath.Join(dir, "kalan")
	default:
		return errors.New("Chrome connection requires macOS, Windows or Linux")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(dir, hostName+".json")
	raw, err := json.Marshal(map[string]any{"name": hostName, "description": "Kalan credit snapshots", "path": bin, "type": "stdio", "allowed_origins": []string{"chrome-extension://" + id + "/"}})
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		if err := exec.Command("reg.exe", "add", `HKCU\Software\Google\Chrome\NativeMessagingHosts\`+hostName, "/ve", "/t", "REG_SZ", "/d", path, "/f").Run(); err != nil {
			return err
		}
	}
	fmt.Println("Connected. Open a billing page and choose Save in Kalan.")
	return nil
}

func native(in io.Reader, out io.Writer) error {
	var n uint32
	if err := binary.Read(in, binary.NativeEndian, &n); err != nil {
		return err
	}
	if n > 4096 {
		return errors.New("billing message exceeds 4 KiB")
	}
	raw := make([]byte, n)
	if _, err := io.ReadFull(in, raw); err != nil {
		return err
	}
	var o kalan.Observation
	err := json.Unmarshal(raw, &o)
	if err == nil {
		err = kalan.Save(o)
	}
	response := map[string]any{"ok": err == nil}
	if err != nil {
		response["error"] = "Could not save this credit snapshot."
	}
	b, _ := json.Marshal(response)
	if err := binary.Write(out, binary.NativeEndian, uint32(len(b))); err != nil {
		return err
	}
	_, err = out.Write(b)
	return err
}
