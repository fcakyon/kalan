//go:build linux

package browser

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

func (s *Store) chromiumDecryptor(ctx context.Context, root browserRoot) (func([]byte, string, int) (string, bool), func() error) {
	app := root.Spec.AppName
	if app == "" {
		app = root.Spec.ID
	}
	var (
		v10Loaded bool
		v10Key    []byte
	)
	v11Decrypt, v11Err := lazyChromiumDecryptor(ctx, root, s, "linux:"+app, func(c context.Context) ([]byte, error) {
		return lookupLinuxSafeStorageKey(c, app, root.Spec.Name)
	}, decryptChromiumCBC)
	decrypt := func(enc []byte, hostKey string, dbVersion int) (string, bool) {
		if !isChromiumVersionPrefix(enc) {
			return "", false
		}
		if enc[2] == '0' {
			if !v10Loaded {
				v10Loaded = true
				v10Key, _ = deriveChromiumCBCKey("peanuts", 1)
			}
			return decryptChromiumCBC(enc, v10Key, hostKey, dbVersion)
		}
		return v11Decrypt(enc, hostKey, dbVersion)
	}
	return decrypt, v11Err
}

func lookupLinuxSafeStorageKey(ctx context.Context, app, displayName string) ([]byte, error) {
	commands := [][]string{
		{"secret-tool", "lookup", "application", app},
		{"secret-tool", "lookup", "xdg:schema", "chrome_libsecret_os_crypt_password_v2"},
		{"kwallet-query", "-r", displayName + " Safe Storage", "kdewallet", "-f", "Chrome Keys"},
	}
	for _, args := range commands {
		callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		cmd := exec.CommandContext(callCtx, args[0], args[1:]...)
		cmd.Stdin = nil
		out, err := cmd.Output()
		cancel()
		if err == nil {
			password := strings.TrimRight(string(out), "\r\n")
			if password != "" {
				return deriveChromiumCBCKey(password, 1)
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, errors.New("safe storage key not found")
}
