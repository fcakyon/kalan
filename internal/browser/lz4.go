package browser

import (
	"bytes"
	"encoding/binary"
)

const maxMozLZ4Size = 64 << 20

var mozLZ4Magic = []byte("mozLz40\x00")

func decompressMozLZ4(data []byte) ([]byte, bool) {
	if len(data) <= 12 || !bytes.HasPrefix(data, mozLZ4Magic) {
		return nil, false
	}
	expected := int(binary.LittleEndian.Uint32(data[8:12]))
	if expected <= 0 || expected > maxMozLZ4Size {
		return nil, false
	}
	src := data[12:]
	out := make([]byte, 0, min(expected, max(len(src)*8, 4096)))
	i := 0
	for i < len(src) {
		token := src[i]
		i++
		litLen := int(token >> 4)
		if litLen == 15 {
			var ok bool
			litLen, i, ok = readLZ4Length(src, i, litLen, expected-len(out))
			if !ok {
				return nil, false
			}
		}
		if litLen > expected-len(out) || i+litLen > len(src) {
			return nil, false
		}
		out = append(out, src[i:i+litLen]...)
		i += litLen
		if i == len(src) {
			break
		}
		if i+2 > len(src) {
			return nil, false
		}
		offset := int(binary.LittleEndian.Uint16(src[i : i+2]))
		i += 2
		matchLen := int(token&0x0f) + 4
		if matchLen == 19 {
			var ok bool
			matchLen, i, ok = readLZ4Length(src, i, matchLen, expected-len(out))
			if !ok {
				return nil, false
			}
		}
		var ok bool
		out, ok = copyMatch(out, offset, matchLen, expected)
		if !ok {
			return nil, false
		}
	}
	if len(out) != expected {
		return nil, false
	}
	return out, true
}

func readLZ4Length(src []byte, i, base, limit int) (int, int, bool) {
	total := base
	for {
		if i >= len(src) {
			return 0, i, false
		}
		b := int(src[i])
		i++
		if b > limit-total {
			return 0, i, false
		}
		total += b
		if b != 255 {
			return total, i, true
		}
	}
}
