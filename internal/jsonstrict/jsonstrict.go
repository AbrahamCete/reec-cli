// Package jsonstrict provides single-pass streaming JSON validation with
// duplicate-key rejection (case-insensitive, as encoding/json matches keys), unpaired UTF-16 surrogate rejection, root-inclusive
// depth limits, and token/member/key/number caps.
package jsonstrict

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits bounds a single JSON document.
type Limits struct {
	MaxDepth             int
	MaxObjectKeys        int
	MaxTotalMembers      int
	MaxTotalTokens       int
	MaxKeyBytes          int
	MaxAggregateKeyBytes int
	MaxNumberBytes       int
}

// StrictLimits returns the small JSON-RPC frame limits used by the MCP server.
func StrictLimits() Limits {
	return Limits{
		MaxDepth:             64,
		MaxObjectKeys:        256,
		MaxTotalMembers:      4096,
		MaxTotalTokens:       16384,
		MaxKeyBytes:          1024,
		MaxAggregateKeyBytes: 64 << 10,
		MaxNumberBytes:       128,
	}
}

// UpstreamLimits returns limits sized for full REec API responses (up to 16 MiB)
// while still enforcing duplicate keys, surrogates, depth, key length, and number caps.
func UpstreamLimits() Limits {
	return Limits{
		MaxDepth:             64,
		MaxObjectKeys:        256,
		MaxTotalMembers:      4_000_000,
		MaxTotalTokens:       16_000_000,
		MaxKeyBytes:          1024,
		MaxAggregateKeyBytes: 16 << 20,
		MaxNumberBytes:       128,
	}
}

type validateStats struct {
	tokens   int
	members  int
	keyBytes int
}

// Validate checks that raw is exactly one well-formed JSON value satisfying lim.
func Validate(raw []byte, lim Limits) error {
	if !utf8.Valid(raw) {
		return errors.New("invalid UTF-8")
	}
	if HasUnpairedSurrogate(raw) {
		return errors.New("unpaired UTF-16 surrogate escape")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	stats := &validateStats{}
	if err := validateValue(dec, 0, lim, stats); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("unexpected trailing JSON tokens")
		}
		return errors.New("unexpected trailing JSON tokens")
	}
	return nil
}

func validateValue(dec *json.Decoder, depth int, lim Limits, stats *validateStats) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	stats.tokens++
	if stats.tokens > lim.MaxTotalTokens {
		return errors.New("JSON token limit exceeded")
	}
	switch v := tok.(type) {
	case json.Number:
		if len(v) > lim.MaxNumberBytes {
			return errors.New("JSON number token exceeds length limit")
		}
		return nil
	case json.Delim:
		switch v {
		case '{':
			if depth+1 > lim.MaxDepth {
				return errors.New("JSON nesting depth exceeded")
			}
			seen := make(map[string]struct{})
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return err
				}
				stats.tokens++
				if stats.tokens > lim.MaxTotalTokens {
					return errors.New("JSON token limit exceeded")
				}
				key, ok := keyTok.(string)
				if !ok {
					return errors.New("expected JSON string key")
				}
				if len(key) > lim.MaxKeyBytes {
					return errors.New("JSON object key exceeds length limit")
				}
				stats.keyBytes += len(key)
				if stats.keyBytes > lim.MaxAggregateKeyBytes {
					return errors.New("aggregate JSON key size exceeded")
				}
				folded := foldKey(key)
				if _, dup := seen[folded]; dup {
					return fmt.Errorf("duplicate key %q", SanitizeKey(key))
				}
				seen[folded] = struct{}{}
				if len(seen) > lim.MaxObjectKeys {
					return errors.New("JSON object key count limit exceeded")
				}
				stats.members++
				if stats.members > lim.MaxTotalMembers {
					return errors.New("total JSON member limit exceeded")
				}
				if err := validateValue(dec, depth+1, lim, stats); err != nil {
					return err
				}
			}
			endTok, err := dec.Token()
			if err != nil {
				return err
			}
			if endDelim, ok := endTok.(json.Delim); !ok || endDelim != '}' {
				return errors.New("unterminated JSON object")
			}
			return nil
		case '[':
			if depth+1 > lim.MaxDepth {
				return errors.New("JSON nesting depth exceeded")
			}
			for dec.More() {
				if err := validateValue(dec, depth+1, lim, stats); err != nil {
					return err
				}
			}
			endTok, err := dec.Token()
			if err != nil {
				return err
			}
			if endDelim, ok := endTok.(json.Delim); !ok || endDelim != ']' {
				return errors.New("unterminated JSON array")
			}
			return nil
		default:
			return errors.New("unexpected JSON delimiter")
		}
	default:
		return nil
	}
}

// foldKey maps keys that encoding/json would match to the same struct field to one string.
// It uses the same Unicode simple folding, so "EUCT" and "euct" count as duplicates.
func foldKey(key string) string {
	return strings.Map(func(r rune) rune {
		for {
			next := unicode.SimpleFold(r)
			if next <= r {
				return next
			}
			r = next
		}
	}, key)
}

// SanitizeKey returns a printable bounded prefix of a duplicate key.
func SanitizeKey(key string) string {
	var b strings.Builder
	count := 0
	for _, r := range key {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) ||
			r == 0x061c || r == 0x200e || r == 0x200f ||
			(r >= 0x202a && r <= 0x202e) ||
			(r >= 0x2066 && r <= 0x2069) ||
			r == 0x2028 || r == 0x2029 {
			continue
		}
		if count >= 64 {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

// HasUnpairedSurrogate reports whether a JSON text contains an unpaired
// UTF-16 surrogate escape (\uD800..\uDFFF without a valid partner).
func HasUnpairedSurrogate(raw []byte) bool {
	inString := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if !inString {
			if c == '"' {
				inString = true
			}
			continue
		}
		if c == '"' {
			inString = false
			continue
		}
		if c != '\\' {
			continue
		}
		if i+1 >= len(raw) {
			return false
		}
		if raw[i+1] != 'u' {
			i++
			continue
		}
		if i+6 > len(raw) {
			return false
		}
		val, ok := parseHex4(raw[i+2 : i+6])
		if !ok {
			return false
		}
		if val >= 0xDC00 && val <= 0xDFFF {
			return true
		}
		if val >= 0xD800 && val <= 0xDBFF {
			if i+12 > len(raw) || raw[i+6] != '\\' || raw[i+7] != 'u' {
				return true
			}
			low, okLow := parseHex4(raw[i+8 : i+12])
			if !okLow || low < 0xDC00 || low > 0xDFFF {
				return true
			}
			i += 11
			continue
		}
		i += 5
	}
	return false
}

func parseHex4(b []byte) (uint16, bool) {
	if len(b) != 4 {
		return 0, false
	}
	var out uint16
	for i := 0; i < 4; i++ {
		c := b[i]
		var d uint16
		switch {
		case c >= '0' && c <= '9':
			d = uint16(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = uint16(c-'A') + 10
		default:
			return 0, false
		}
		out = (out << 4) | d
	}
	return out, true
}

// ParseExactInt64 parses an exact JSON integer token without accepting floats,
// scientific notation, leading zeros, or leading plus signs.
func ParseExactInt64(raw []byte) (int64, error) {
	b := bytes.Trim(raw, " \t\r\n")
	if len(b) == 0 {
		return 0, errors.New("empty JSON number")
	}
	i := 0
	if b[0] == '-' {
		i = 1
		if len(b) == 1 {
			return 0, errors.New("invalid JSON integer")
		}
	}
	if len(b)-i > 1 && b[i] == '0' {
		return 0, errors.New("leading zeros are not allowed")
	}
	for ; i < len(b); i++ {
		if b[i] < '0' || b[i] > '9' {
			return 0, errors.New("expected exact integer")
		}
	}
	return strconv.ParseInt(string(b), 10, 64)
}
