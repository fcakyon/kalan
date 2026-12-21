package browser

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	levelDBBlockSize  = 32 * 1024
	levelDBFooterSize = 48
	levelDBTableMagic = 0xdb4775248b80fb57
	maxSnappyBlock    = 16 << 20
)

type levelDBEntry struct {
	key        []byte
	value      []byte
	isDeletion bool
	sequence   uint64
}

func (s *Store) readChromiumLocalStorage(root browserRoot, origin, targetKey string) ([]StorageProfile, error) {
	dirs, err := sortedChromiumProfileDirs(root.Dir)
	if err != nil {
		return nil, err
	}
	var metaMap map[string]profileMeta
	if !s.filterAll() {
		metaMap = loadChromiumProfileMeta(root.Dir)
	}
	var out []StorageProfile
	var permErr error
	for _, dir := range dirs {
		if !s.matchesProfile(dir, metaMap[dir]) {
			continue
		}
		ldbDir := filepath.Join(root.Dir, dir, "Local Storage", "leveldb")
		val, ok, readErr := readLevelDBLocalStorageValue(ldbDir, origin, targetKey)
		if errors.Is(readErr, os.ErrPermission) {
			permErr = os.ErrPermission
			continue
		}
		if !ok || val == "" {
			continue
		}
		out = append(out, StorageProfile{Value: val})
	}
	return out, permErr
}

func readLevelDBLocalStorageValue(dir, origin, targetKey string) (string, bool, error) {
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return "", false, err
	}
	var names []string
	for _, e := range dirEntries {
		if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	files, permErr := liveLevelDBFiles(dir, names)
	sort.Strings(files)

	normOrigin := strings.TrimSuffix(strings.TrimSpace(origin), "/")
	reqScheme, reqHost := splitOriginSchemeHost(normOrigin)
	var (
		hasBest bool
		bestVal []byte
		bestDel bool
		bestSeq uint64
	)
	consider := func(entry levelDBEntry) {
		entryOrigin, entryKey, ok := decodeLocalStorageKey(entry.key)
		if !ok || entryKey != targetKey || !localStorageOriginMatches(entryOrigin, normOrigin, reqScheme, reqHost) {
			return
		}
		if !hasBest || entry.sequence > bestSeq || (entry.sequence == bestSeq && !entry.isDeletion) {
			hasBest = true
			bestVal = append(bestVal[:0], entry.value...)
			bestDel = entry.isDeletion
			bestSeq = entry.sequence
		}
	}

	for _, name := range files {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				permErr = os.ErrPermission
			}
			continue
		}
		if strings.EqualFold(filepath.Ext(name), ".log") {
			visitLevelDBLogRecords(data, func(rec []byte) {
				visitLevelDBWriteBatch(rec, consider)
			})
		} else {
			visitLevelDBTableEntries(data, consider)
		}
	}
	if !hasBest || bestDel {
		return "", false, permErr
	}
	val, ok := decodeLocalStorageValue(bestVal)
	return val, ok, permErr
}

type manifestState struct {
	hasLogNum  bool
	logNum     uint64
	prevLogNum uint64
	hasNext    bool
	hasLastSeq bool
	tables     map[struct{ level, number uint64 }]bool
	added      map[struct{ level, number uint64 }]bool
	deleted    map[struct{ level, number uint64 }]bool
}

func liveLevelDBFiles(dir string, names []string) ([]string, error) {
	var candidates []string
	hasCurrent := false
	for _, name := range names {
		if name == "CURRENT" {
			hasCurrent = true
		}
		ext := strings.ToLower(filepath.Ext(name))
		if ext == ".log" || ext == ".ldb" || ext == ".sst" {
			candidates = append(candidates, name)
		}
	}
	if !hasCurrent {
		return candidates, nil
	}
	currentBytes, err := os.ReadFile(filepath.Join(dir, "CURRENT"))
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return nil, os.ErrPermission
		}
		return nil, nil
	}
	if !bytes.HasSuffix(currentBytes, []byte("\n")) {
		return nil, nil
	}
	manifestName := strings.TrimSuffix(string(currentBytes), "\n")
	if !strings.HasPrefix(manifestName, "MANIFEST-") {
		return nil, nil
	}
	manifestData, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return nil, os.ErrPermission
		}
		return nil, nil
	}
	state := manifestState{
		tables:  make(map[struct{ level, number uint64 }]bool),
		added:   make(map[struct{ level, number uint64 }]bool),
		deleted: make(map[struct{ level, number uint64 }]bool),
	}
	valid := true
	visitLevelDBLogRecords(manifestData, func(rec []byte) {
		if valid && !state.apply(rec) {
			valid = false
		}
	})
	if !valid || !state.hasLogNum || !state.hasNext || !state.hasLastSeq {
		return nil, nil
	}
	liveTables := make(map[uint64]bool, len(state.tables))
	for t := range state.tables {
		liveTables[t.number] = true
	}
	var selected []string
	for _, name := range candidates {
		ext := strings.ToLower(filepath.Ext(name))
		num, err := strconv.ParseUint(strings.TrimSuffix(name, filepath.Ext(name)), 10, 64)
		if err != nil {
			continue
		}
		if ext == ".log" {
			if num >= state.logNum || num == state.prevLogNum {
				selected = append(selected, name)
			}
		} else if liveTables[num] {
			selected = append(selected, name)
		}
	}
	return selected, nil
}

func (m *manifestState) apply(data []byte) bool {
	type tableKey = struct{ level, number uint64 }
	clear(m.added)
	clear(m.deleted)
	readSlice := func(off int) (int, bool) {
		n, next, ok := readVarint64(data, off)
		if !ok || n > uint64(len(data)-next) {
			return 0, false
		}
		return next + int(n), true
	}
	readLevel := func(off int) (uint64, int, bool) {
		level, next, ok := readVarint64(data, off)
		if !ok || level >= 7 {
			return 0, off, false
		}
		return level, next, true
	}
	off := 0
	for off < len(data) {
		tag, next, ok := readVarint64(data, off)
		if !ok {
			return false
		}
		off = next
		switch tag {
		case 1:
			off, ok = readSlice(off)
		case 2:
			var n uint64
			n, off, ok = readVarint64(data, off)
			m.logNum, m.hasLogNum = n, true
		case 3:
			_, off, ok = readVarint64(data, off)
			m.hasNext = true
		case 4:
			var seq uint64
			seq, off, ok = readVarint64(data, off)
			if seq > ^uint64(0)>>8 {
				return false
			}
			m.hasLastSeq = true
		case 5:
			_, off, ok = readLevel(off)
			if ok {
				off, ok = readSlice(off)
			}
		case 6:
			var level, number uint64
			level, off, ok = readLevel(off)
			if ok {
				number, off, ok = readVarint64(data, off)
				m.deleted[tableKey{level, number}] = true
			}
		case 7:
			var level, number uint64
			level, off, ok = readLevel(off)
			if ok {
				number, off, ok = readVarint64(data, off)
			}
			if ok {
				_, off, ok = readVarint64(data, off)
			}
			if ok {
				off, ok = readSlice(off)
			}
			if ok {
				off, ok = readSlice(off)
			}
			m.added[tableKey{level, number}] = true
		case 9:
			m.prevLogNum, off, ok = readVarint64(data, off)
		default:
			return false
		}
		if !ok {
			return false
		}
	}
	for t := range m.deleted {
		delete(m.tables, t)
	}
	for t := range m.added {
		m.tables[t] = true
	}
	return true
}

var levelDBCRC32Table = crc32.MakeTable(crc32.Castagnoli)

func levelDBMaskedCRC32(data []byte) uint32 {
	crc := crc32.Checksum(data, levelDBCRC32Table)
	return ((crc >> 15) | (crc << 17)) + 0xa282ead8
}

func visitLevelDBLogRecords(data []byte, visit func([]byte)) {
	var buf []byte
	fragmented := false
	for off := 0; off < len(data); off += levelDBBlockSize {
		blockEnd := min(off+levelDBBlockSize, len(data))
		pos := off
		for pos+7 <= blockEnd {
			wantCRC := binary.LittleEndian.Uint32(data[pos : pos+4])
			length := int(binary.LittleEndian.Uint16(data[pos+4 : pos+6]))
			recType := data[pos+6]
			pos += 7
			if length == 0 && recType == 0 {
				break
			}
			if pos+length > blockEnd {
				break
			}
			chunk := data[pos : pos+length]
			pos += length
			if levelDBMaskedCRC32(data[pos-length-1:pos]) != wantCRC {
				fragmented = false
				buf = buf[:0]
				continue
			}
			switch recType {
			case 1:
				fragmented = false
				visit(chunk)
			case 2:
				fragmented = true
				buf = append(buf[:0], chunk...)
			case 3:
				if fragmented {
					buf = append(buf, chunk...)
				}
			case 4:
				if fragmented {
					buf = append(buf, chunk...)
					visit(buf)
					buf = buf[:0]
					fragmented = false
				}
			}
		}
	}
}

func visitLevelDBWriteBatch(data []byte, visit func(levelDBEntry)) {
	if len(data) < 12 {
		return
	}
	seq := binary.LittleEndian.Uint64(data[:8])
	count := int(binary.LittleEndian.Uint32(data[8:12]))
	maxSeq := ^uint64(0) >> 8
	if seq > maxSeq || count < 0 || uint64(max(count-1, 0)) > maxSeq-seq || count > (len(data)-12)/2 {
		return
	}
	readBytes := func(off int) ([]byte, int, bool) {
		n, next, ok := readVarint32(data, off)
		if !ok || uint64(n) > uint64(len(data)-next) {
			return nil, next, false
		}
		return data[next : next+int(n)], next + int(n), true
	}
	off := 12
	for i := 0; i < count; i++ {
		if off >= len(data) {
			return
		}
		tag := data[off]
		off++
		key, next, ok := readBytes(off)
		if !ok {
			return
		}
		off = next
		switch tag {
		case 0:
			visit(levelDBEntry{key: key, isDeletion: true, sequence: seq + uint64(i)})
		case 1:
			val, nextVal, ok := readBytes(off)
			if !ok {
				return
			}
			off = nextVal
			visit(levelDBEntry{key: key, value: val, sequence: seq + uint64(i)})
		default:
			return
		}
	}
}

func visitLevelDBTableEntries(data []byte, visit func(levelDBEntry)) {
	if len(data) < levelDBFooterSize {
		return
	}
	footer := data[len(data)-levelDBFooterSize:]
	if binary.LittleEndian.Uint64(footer[40:48]) != levelDBTableMagic {
		return
	}
	_, off, ok := readBlockHandle(footer, 0)
	if !ok {
		return
	}
	indexHandle, _, ok := readBlockHandle(footer, off)
	if !ok {
		return
	}
	indexBlock, ok := readLevelDBBlock(data, indexHandle)
	if !ok {
		return
	}
	parseLevelDBDataBlock(indexBlock, false, func(idxEntry levelDBEntry) {
		handle, _, ok := readBlockHandle(idxEntry.value, 0)
		if !ok {
			return
		}
		block, ok := readLevelDBBlock(data, handle)
		if !ok {
			return
		}
		parseLevelDBDataBlock(block, true, visit)
	})
}

type levelDBBlockHandle struct {
	offset int
	size   int
}

func readBlockHandle(data []byte, off int) (levelDBBlockHandle, int, bool) {
	pos, next, ok := readVarint64(data, off)
	if !ok {
		return levelDBBlockHandle{}, next, false
	}
	size, next, ok := readVarint64(data, next)
	if !ok || pos > uint64(maxSnappyBlock*16) || size > uint64(maxSnappyBlock) {
		return levelDBBlockHandle{}, next, false
	}
	return levelDBBlockHandle{offset: int(pos), size: int(size)}, next, true
}

func readLevelDBBlock(data []byte, h levelDBBlockHandle) ([]byte, bool) {
	if h.offset < 0 || h.size < 0 || h.offset > len(data) || len(data)-h.offset < h.size+5 {
		return nil, false
	}
	raw := data[h.offset : h.offset+h.size]
	switch data[h.offset+h.size] {
	case 0:
		return raw, true
	case 1:
		return decompressSnappy(raw, maxSnappyBlock)
	default:
		return nil, false
	}
}

func parseLevelDBDataBlock(block []byte, internal bool, visit func(levelDBEntry)) {
	if len(block) < 4 {
		return
	}
	restarts := int(binary.LittleEndian.Uint32(block[len(block)-4:]))
	if restarts < 0 || restarts > (len(block)-4)/4 {
		return
	}
	limit := len(block) - (restarts+1)*4
	var lastKey []byte
	off := 0
	for off < limit {
		shared, next, ok := readVarint32(block, off)
		if !ok {
			return
		}
		nonShared, next, ok := readVarint32(block, next)
		if !ok {
			return
		}
		valLen, next, ok := readVarint32(block, next)
		if !ok {
			return
		}
		if uint64(shared) > uint64(len(lastKey)) || uint64(nonShared) > uint64(limit-next) {
			return
		}
		lastKey = append(lastKey[:int(shared)], block[next:next+int(nonShared)]...)
		off = next + int(nonShared)
		if uint64(valLen) > uint64(limit-off) {
			return
		}
		val := block[off : off+int(valLen)]
		off += int(valLen)
		if !internal {
			visit(levelDBEntry{key: lastKey, value: val})
			continue
		}
		if len(lastKey) < 8 {
			continue
		}
		tag := binary.LittleEndian.Uint64(lastKey[len(lastKey)-8:])
		valType := tag & 0xff
		if valType > 1 {
			continue
		}
		visit(levelDBEntry{
			key:        lastKey[:len(lastKey)-8],
			value:      val,
			isDeletion: valType == 0,
			sequence:   tag >> 8,
		})
	}
}

func decodeLocalStorageKey(data []byte) (string, string, bool) {
	if origin, key, ok := decodeLocalStorageKeyFrom(data, 1, true); ok {
		return origin, key, true
	}
	return decodeLocalStorageKeyFrom(data, 0, false)
}

func decodeLocalStorageKeyFrom(data []byte, start int, requirePrefix bool) (string, string, bool) {
	if requirePrefix && (len(data) == 0 || data[0] != 0x5f) {
		return "", "", false
	}
	if start < 0 || start >= len(data) {
		return "", "", false
	}
	split := bytes.IndexByte(data[start:], 0x00)
	if split < 0 || start+split+1 >= len(data) {
		return "", "", false
	}
	originText, ok := decodeChromiumText(data[start : start+split])
	if !ok {
		return "", "", false
	}
	key, ok := decodeLocalStorageValue(data[start+split+1:])
	if !ok {
		return "", "", false
	}
	origin := normalizeStorageKeyOrigin(originText)
	if origin == "" {
		return "", "", false
	}
	if !requirePrefix && !strings.Contains(origin, "://") && !strings.Contains(origin, ".") && origin != "localhost" && !strings.HasPrefix(origin, "localhost:") {
		return "", "", false
	}
	return origin, key, true
}

func normalizeStorageKeyOrigin(value string) string {
	trimmed := strings.TrimSpace(value)
	if idx := strings.IndexByte(trimmed, '^'); idx >= 0 {
		// Ignore cross-site partitioned StorageKeys so they cannot shadow first-party entries.
		if suffix := trimmed[idx+1:]; suffix != "" && suffix != "0" {
			return ""
		}
		trimmed = trimmed[:idx]
	}
	if u, err := url.Parse(trimmed); err == nil && u.Scheme != "" && u.Host != "" {
		return u.Scheme + "://" + u.Host
	}
	if slash := strings.IndexByte(trimmed, '/'); slash >= 0 {
		trimmed = trimmed[:slash]
	}
	return strings.TrimSuffix(trimmed, "/")
}

func localStorageOriginMatches(storageOrigin, requested, reqScheme, reqHost string) bool {
	if storageOrigin == requested {
		return true
	}
	sScheme, sHost := splitOriginSchemeHost(storageOrigin)
	if sScheme != "" && reqScheme != "" && sScheme != reqScheme {
		return false
	}
	return sHost != "" && sHost == reqHost
}

func splitOriginSchemeHost(raw string) (string, string) {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	}
	if slash := strings.IndexByte(raw, '/'); slash >= 0 {
		raw = raw[:slash]
	}
	return "", strings.ToLower(raw)
}

func decodeLocalStorageValue(data []byte) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	if s, ok := decodePrefixedString(data); ok {
		return s, true
	}
	return decodeChromiumTextRaw(data)
}

func decodePrefixedString(data []byte) (string, bool) {
	if len(data) <= 1 {
		return "", false
	}
	payload := data[1:]
	switch data[0] {
	case 0:
		return decodeUTF16LE(payload)
	case 1:
		return decodeLatin1(payload), true
	default:
		return "", false
	}
}

func decodeChromiumText(data []byte) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	if s, ok := decodePrefixedString(data); ok {
		return trimControl(s), true
	}
	s, ok := decodeChromiumTextRaw(data)
	return trimControl(s), ok
}

func decodeChromiumTextRaw(data []byte) (string, bool) {
	if looksLikeUTF16LE(data) {
		if s, ok := decodeUTF16LE(data); ok {
			return s, true
		}
	}
	if utf8.Valid(data) {
		return string(data), true
	}
	if s, ok := decodeUTF16LE(data); ok {
		return s, true
	}
	return decodeLatin1(data), true
}

func decodeUTF16LE(data []byte) (string, bool) {
	if len(data)%2 != 0 {
		return "", false
	}
	u16 := make([]uint16, len(data)/2)
	for i := range u16 {
		u16[i] = binary.LittleEndian.Uint16(data[i*2 : i*2+2])
	}
	return string(utf16.Decode(u16)), true
}

func decodeLatin1(data []byte) string {
	ascii := true
	for _, b := range data {
		if b >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return string(data)
	}
	runes := make([]rune, len(data))
	for i, b := range data {
		runes[i] = rune(b)
	}
	return string(runes)
}

func looksLikeUTF16LE(data []byte) bool {
	if len(data) < 6 || len(data)%2 != 0 {
		return false
	}
	limit := min(len(data), 64)
	zeros, checked := 0, 0
	for i := 1; i < limit; i += 2 {
		checked++
		if data[i] == 0 {
			zeros++
		}
	}
	return checked >= 4 && float64(zeros)/float64(checked) > 0.6
}

func trimControl(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}
