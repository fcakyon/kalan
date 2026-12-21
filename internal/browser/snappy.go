package browser

import (
	"encoding/binary"
	"math"
)

func decompressSnappy(src []byte, maxLen int) ([]byte, bool) {
	expected, idx, ok := readVarint32(src, 0)
	if !ok || expected > uint32(maxLen) {
		return nil, false
	}
	out := make([]byte, 0, min(int(expected), max(len(src)*8, 4096)))
	for idx < len(src) {
		tag := src[idx]
		idx++
		var length, offset int
		switch tag & 0x03 {
		case 0:
			length = int(tag >> 2)
			if length < 60 {
				length++
			} else {
				extra := length - 59
				if idx+extra > len(src) {
					return nil, false
				}
				length = 0
				for i := 0; i < extra; i++ {
					length |= int(src[idx+i]) << (8 * i)
				}
				length++
				idx += extra
			}
			if length <= 0 || length > int(expected)-len(out) || idx+length > len(src) {
				return nil, false
			}
			out = append(out, src[idx:idx+length]...)
			idx += length
			continue
		case 1:
			if idx >= len(src) {
				return nil, false
			}
			length = int((tag>>2)&0x07) + 4
			offset = (int(tag>>5) << 8) | int(src[idx])
			idx++
		case 2:
			if idx+2 > len(src) {
				return nil, false
			}
			length = int(tag>>2) + 1
			offset = int(binary.LittleEndian.Uint16(src[idx : idx+2]))
			idx += 2
		case 3:
			if idx+4 > len(src) {
				return nil, false
			}
			length = int(tag>>2) + 1
			offset = int(binary.LittleEndian.Uint32(src[idx : idx+4]))
			idx += 4
		}
		out, ok = copyMatch(out, offset, length, int(expected))
		if !ok {
			return nil, false
		}
	}
	if len(out) != int(expected) {
		return nil, false
	}
	return out, true
}

func copyMatch(out []byte, offset, length, expected int) ([]byte, bool) {
	if offset <= 0 || offset > len(out) || length <= 0 || length > expected-len(out) {
		return nil, false
	}
	start := len(out) - offset
	if offset >= length {
		return append(out, out[start:start+length]...), true
	}
	for i := 0; i < length; i++ {
		out = append(out, out[start+i])
	}
	return out, true
}

func readVarint64(data []byte, offset int) (uint64, int, bool) {
	v, n := binary.Uvarint(data[offset:])
	if n <= 0 {
		return 0, offset, false
	}
	return v, offset + n, true
}

func readVarint32(data []byte, offset int) (uint32, int, bool) {
	v, next, ok := readVarint64(data, offset)
	if !ok || v > math.MaxUint32 {
		return 0, offset, false
	}
	return uint32(v), next, true
}
