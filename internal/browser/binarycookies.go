package browser

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"time"
)

var (
	coreDataEpoch    = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	errInvalidCookie = errors.New("invalid binarycookies file")
)

func (s *Store) readSafariProfiles(domains []string, now time.Time) ([]CookieProfile, error) {
	files, permErr := safariCookieFiles(s.homes())
	var profiles []CookieProfile
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				permErr = os.ErrPermission
			}
			continue
		}
		cookies, err := parseBinaryCookies(data, domains, now)
		if err != nil || len(cookies) == 0 {
			continue
		}
		profiles = append(profiles, CookieProfile{Cookies: cookies})
	}
	return profiles, permErr
}

func parseBinaryCookies(data []byte, domains []string, now time.Time) ([]Cookie, error) {
	if len(data) < 8 || string(data[:4]) != "cook" {
		return nil, errInvalidCookie
	}
	pageCount := int(binary.BigEndian.Uint32(data[4:8]))
	off := 8
	if pageCount < 0 || pageCount > (len(data)-off)/4 {
		return nil, errInvalidCookie
	}
	sizes := make([]int, pageCount)
	for i := range sizes {
		sizes[i] = int(binary.BigEndian.Uint32(data[off : off+4]))
		off += 4
	}
	var cookies []Cookie
	for _, size := range sizes {
		if size < 8 || size > len(data)-off {
			return nil, errInvalidCookie
		}
		page, err := parseBinaryCookiePage(data[off:off+size], domains, now)
		if err != nil {
			return nil, err
		}
		cookies = append(cookies, page...)
		off += size
	}
	return cookies, nil
}

func parseBinaryCookiePage(page []byte, domains []string, now time.Time) ([]Cookie, error) {
	if len(page) < 8 {
		return nil, errInvalidCookie
	}
	count := int(binary.LittleEndian.Uint32(page[4:8]))
	if count == 0 {
		return nil, nil
	}
	if count < 0 || count > (len(page)-8)/4 {
		return nil, errInvalidCookie
	}
	var cookies []Cookie
	for i := 0; i < count; i++ {
		recOff := int(binary.LittleEndian.Uint32(page[8+i*4 : 12+i*4]))
		if recOff < 0 || recOff > len(page)-56 {
			continue
		}
		if c, ok := parseBinaryCookieRecord(page, recOff, domains, now); ok {
			cookies = append(cookies, c)
		}
	}
	return cookies, nil
}

func parseBinaryCookieRecord(page []byte, off int, domains []string, now time.Time) (Cookie, bool) {
	size := int(binary.LittleEndian.Uint32(page[off : off+4]))
	if size < 56 || size > len(page)-off {
		return Cookie{}, false
	}
	limit := off + size
	expRef := math.Float64frombits(binary.LittleEndian.Uint64(page[off+40 : off+48]))
	var expires time.Time
	if expRef > 0 && !math.IsNaN(expRef) && !math.IsInf(expRef, 0) && expRef < 2e11 {
		sec, frac := math.Modf(expRef)
		expires = time.Unix(coreDataEpoch.Unix()+int64(sec), int64(frac*1e9)).UTC()
		if !expires.After(now) {
			return Cookie{}, false
		}
	}

	urlOff := int(binary.LittleEndian.Uint32(page[off+16 : off+20]))
	rawDomain, ok := readBinaryCookieString(page, off, urlOff, limit)
	if !ok || rawDomain == "" || !domainMatches(rawDomain, domains) {
		return Cookie{}, false
	}
	flags := binary.LittleEndian.Uint32(page[off+8 : off+12])
	nameOff := int(binary.LittleEndian.Uint32(page[off+20 : off+24]))
	pathOff := int(binary.LittleEndian.Uint32(page[off+24 : off+28]))
	valOff := int(binary.LittleEndian.Uint32(page[off+28 : off+32]))

	name, ok := readBinaryCookieString(page, off, nameOff, limit)
	if !ok || name == "" {
		return Cookie{}, false
	}
	path, _ := readBinaryCookieString(page, off, pathOff, limit)
	value, _ := readBinaryCookieString(page, off, valOff, limit)
	return newCookie(rawDomain, name, path, value, expires, flags&0x1 != 0, flags&0x4 != 0), true
}

func readBinaryCookieString(page []byte, base, rel, limit int) (string, bool) {
	if rel < 0 || rel >= limit-base {
		return "", false
	}
	start := base + rel
	slice := page[start:limit]
	end := bytes.IndexByte(slice, 0)
	if end < 0 {
		end = len(slice)
	}
	if end == 0 {
		return "", false
	}
	return string(slice[:end]), true
}
