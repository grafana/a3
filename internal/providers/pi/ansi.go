package pi

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// stripVT removes ANSI/VT escape sequences (CSI, OSC, and single-char ESC) and
// non-printable control characters, preserving newlines and tabs.
func stripVT(input string) string {
	if input == "" {
		return ""
	}
	var out strings.Builder
	out.Grow(len(input))
	for i := 0; i < len(input); {
		b := input[i]
		if b == 0x1b {
			i++
			if i >= len(input) {
				break
			}
			switch input[i] {
			case '[':
				// CSI sequence: ESC [ params intermediates final (0x40-0x7E)
				i++
				for i < len(input) && (input[i] < 0x40 || input[i] > 0x7e) {
					i++
				}
				if i < len(input) {
					i++
				}
			case ']':
				// OSC sequence: ESC ] ... (BEL or ST)
				i++
				for i < len(input) {
					if input[i] == 0x07 {
						i++
						break
					}
					if input[i] == 0x1b && i+1 < len(input) && input[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
			case 'P', 'X', '^', '_':
				// DCS/SOS/PM/APC: terminated by ST (ESC \)
				i++
				for i < len(input) {
					if input[i] == 0x1b && i+1 < len(input) && input[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
			default:
				// Two-byte ESC sequence (e.g. ESC ( B)
				if input[i] >= 0x20 && input[i] <= 0x2f {
					for i < len(input) && input[i] >= 0x20 && input[i] <= 0x2f {
						i++
					}
				}
				if i < len(input) {
					i++
				}
			}
			continue
		}
		if b == '\r' {
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(input[i:])
		i += size
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			out.WriteRune(r)
		}
	}
	return out.String()
}

// stripVTSingleLine removes VT sequences, turns control characters and line
// breaks into spaces, and trims surrounding space.
func stripVTSingleLine(input string) string {
	cleaned := stripVT(input)
	if cleaned == "" {
		return ""
	}
	var out strings.Builder
	out.Grow(len(cleaned))
	for _, r := range cleaned {
		if r == '\n' || r == '\t' || unicode.IsControl(r) {
			out.WriteByte(' ')
		} else {
			out.WriteRune(r)
		}
	}
	return strings.TrimSpace(out.String())
}

// boundString truncates s to at most maxBytes on a UTF-8 boundary.
func boundString(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.ValidString(s[:end]) {
		end--
	}
	return s[:end] + "…"
}
