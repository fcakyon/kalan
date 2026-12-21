//go:build windows

package browser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	crypt32DLL         = syscall.NewLazyDLL("crypt32.dll")
	kernel32DLL        = syscall.NewLazyDLL("kernel32.dll")
	procCryptUnprotect = crypt32DLL.NewProc("CryptUnprotectData")
	procLocalFree      = kernel32DLL.NewProc("LocalFree")
)

type dataBlob struct {
	cbData uint32
	pbData *byte
}

func (s *Store) chromiumDecryptor(ctx context.Context, root browserRoot) (func([]byte, string, int) (string, bool), func() error) {
	return lazyChromiumDecryptor(ctx, root, s, "windows:"+root.Dir, func(_ context.Context) ([]byte, error) {
		return lookupWindowsSafeStorageKey(root.Dir)
	}, decryptChromiumGCM)
}

func lookupWindowsSafeStorageKey(rootDir string) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(rootDir, "Local State"))
	if err != nil {
		return nil, err
	}
	var state struct {
		OSCrypt struct {
			EncryptedKey string `json:"encrypted_key"`
		} `json:"os_crypt"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, err
	}
	decoded, err := base64.StdEncoding.DecodeString(state.OSCrypt.EncryptedKey)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(decoded, []byte("DPAPI")) {
		return nil, errors.New("unexpected os_crypt key prefix")
	}
	return dpapiUnprotect(decoded[5:])
}

func dpapiUnprotect(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("empty DPAPI payload")
	}
	in := dataBlob{cbData: uint32(len(data)), pbData: &data[0]}
	var out dataBlob
	r1, _, err := procCryptUnprotect.Call(
		uintptr(unsafe.Pointer(&in)),
		0,
		0,
		0,
		0,
		0,
		uintptr(unsafe.Pointer(&out)),
	)
	if r1 == 0 {
		return nil, err
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.pbData)))
	return append([]byte(nil), unsafe.Slice(out.pbData, out.cbData)...), nil
}
