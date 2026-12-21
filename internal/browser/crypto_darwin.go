//go:build darwin

package browser

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

const errSecItemNotFound = 44

func (s *Store) chromiumDecryptor(ctx context.Context, root browserRoot) (func([]byte, string, int) (string, bool), func() error) {
	cacheID := root.Spec.ID
	if len(root.Spec.Labels) > 0 {
		cacheID = root.Spec.Labels[0].Service + "\x00" + root.Spec.Labels[0].Account
	}
	return lazyChromiumDecryptor(ctx, root, s, "darwin:"+cacheID, func(c context.Context) ([]byte, error) {
		return lookupDarwinSafeStorageKey(c, root.Spec.Labels)
	}, decryptChromiumCBC)
}

func lookupDarwinSafeStorageKey(ctx context.Context, labels []safeStorageLabel) ([]byte, error) {
	for _, label := range labels {
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		cmd := exec.CommandContext(callCtx, "/usr/bin/security", "find-generic-password", "-w", "-s", label.Service, "-a", label.Account)
		cmd.Stdin = nil
		out, err := cmd.Output()
		cancel()
		if err == nil {
			password := strings.TrimRight(string(out), "\r\n")
			if password == "" {
				return nil, ErrAccessDenied
			}
			return deriveChromiumCBCKey(password, 1003)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == errSecItemNotFound {
			continue
		}
		// Stop after the first denial or prompt cancellation to avoid repeated prompts.
		return nil, ErrAccessDenied
	}
	return nil, errors.New("safe storage key not found")
}
