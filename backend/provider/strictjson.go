package provider

import (
	"encoding/json"
	"errors"
	"unicode/utf8"
)

// validateStrictJSON refuses JSON that encoding/json would silently repair:
// invalid UTF-8 bytes and unpaired \u surrogate escapes. Accepting either
// would adopt lossy text into a paid artifact. Structural validity is checked
// with encoding/json; the string scan only adds Unicode strictness.
func validateStrictJSON(b []byte) error {
	if !utf8.Valid(b) {
		return errors.New("invalid UTF-8 in provider JSON")
	}
	if !json.Valid(b) {
		return errors.New("malformed provider JSON")
	}
	inString := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if !inString {
			if c == '"' {
				inString = true
			}
			continue
		}
		switch c {
		case '"':
			inString = false
		case '\\':
			i++
			if i >= len(b) {
				return errors.New("truncated JSON escape")
			}
			if b[i] != 'u' {
				continue
			}
			r, ok := hexQuad(b, i+1)
			if !ok {
				return errors.New("malformed JSON unicode escape")
			}
			i += 4
			switch {
			case r >= 0xDC00 && r <= 0xDFFF:
				return errors.New("unpaired low surrogate in provider JSON")
			case r >= 0xD800 && r <= 0xDBFF:
				if i+6 >= len(b) || b[i+1] != '\\' || b[i+2] != 'u' {
					return errors.New("unpaired high surrogate in provider JSON")
				}
				low, ok := hexQuad(b, i+3)
				if !ok || low < 0xDC00 || low > 0xDFFF {
					return errors.New("unpaired high surrogate in provider JSON")
				}
				i += 6
			}
		}
	}
	return nil
}

func hexQuad(b []byte, at int) (rune, bool) {
	if at+4 > len(b) {
		return 0, false
	}
	var r rune
	for _, c := range b[at : at+4] {
		r <<= 4
		switch {
		case c >= '0' && c <= '9':
			r |= rune(c - '0')
		case c >= 'a' && c <= 'f':
			r |= rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			r |= rune(c-'A') + 10
		default:
			return 0, false
		}
	}
	return r, true
}
