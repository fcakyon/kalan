package browser

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"crypto/sha256"
	"unicode/utf8"
)

var chromiumCBCIV = bytes.Repeat([]byte{0x20}, aes.BlockSize)

func deriveChromiumCBCKey(password string, iterations int) ([]byte, error) {
	return pbkdf2.Key(sha1.New, password, []byte("saltysalt"), iterations, aes.BlockSize)
}

func isChromiumVersionPrefix(enc []byte) bool {
	return len(enc) > 3 && enc[0] == 'v' && enc[1] == '1' && (enc[2] == '0' || enc[2] == '1')
}

func lazyChromiumDecryptor(
	ctx context.Context,
	root browserRoot,
	s *Store,
	cacheID string,
	load func(context.Context) ([]byte, error),
	decryptWithKey func(enc, key []byte, hostKey string, dbVersion int) (string, bool),
) (func([]byte, string, int) (string, bool), func() error) {
	var (
		loaded  bool
		key     []byte
		loadErr error
	)
	decrypt := func(enc []byte, hostKey string, dbVersion int) (string, bool) {
		if !isChromiumVersionPrefix(enc) {
			return "", false
		}
		if !loaded {
			loaded = true
			key, loadErr = s.fetchKey(ctx, root, cacheID, load)
		}
		if loadErr != nil {
			return "", false
		}
		return decryptWithKey(enc, key, hostKey, dbVersion)
	}
	return decrypt, func() error { return loadErr }
}

func stripHostHash(plain []byte, hostKey string, dbVersion int) (string, bool) {
	if dbVersion >= 24 {
		sum := sha256.Sum256([]byte(hostKey))
		if len(plain) < len(sum) || !bytes.Equal(plain[:len(sum)], sum[:]) {
			return "", false
		}
		plain = plain[len(sum):]
	}
	if !utf8.Valid(plain) {
		return "", false
	}
	return string(plain), true
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, bool) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, false
	}
	pad := int(data[len(data)-1])
	if pad == 0 || pad > blockSize || pad > len(data) {
		return nil, false
	}
	for _, b := range data[len(data)-pad:] {
		if int(b) != pad {
			return nil, false
		}
	}
	return data[:len(data)-pad], true
}

func decryptChromiumCBC(enc, key []byte, hostKey string, dbVersion int) (string, bool) {
	if !isChromiumVersionPrefix(enc) || len(key) != aes.BlockSize {
		return "", false
	}
	payload := enc[3:]
	if len(payload) == 0 || len(payload)%aes.BlockSize != 0 {
		return "", false
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", false
	}
	plain := make([]byte, len(payload))
	cipher.NewCBCDecrypter(block, chromiumCBCIV).CryptBlocks(plain, payload)
	unpadded, ok := pkcs7Unpad(plain, aes.BlockSize)
	if !ok {
		return "", false
	}
	return stripHostHash(unpadded, hostKey, dbVersion)
}

func decryptChromiumGCM(enc, key []byte, hostKey string, dbVersion int) (string, bool) {
	const nonceSize = 12
	if !isChromiumVersionPrefix(enc) || len(key) != 32 || len(enc) < 3+nonceSize+16 {
		return "", false
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", false
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", false
	}
	plain, err := aead.Open(nil, enc[3:3+nonceSize], enc[3+nonceSize:], nil)
	if err != nil {
		return "", false
	}
	return stripHostHash(plain, hostKey, dbVersion)
}
