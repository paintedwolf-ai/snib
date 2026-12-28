package data

import (
	"fmt"
	"sort"
	"unicode/utf8"
)

type lineIndex struct {
	raw        []byte
	lineStarts []int // 1-indexed: lineStarts[1] == 0
}

func newLineIndex(raw []byte) *lineIndex {
	starts := []int{0, 0}
	for i, b := range raw {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}
	return &lineIndex{raw: raw, lineStarts: starts}
}

// offsetToLineCol converts a 0-based byte offset into 1-based line and 1-based UTF-8 byte column.
func (li *lineIndex) offsetToLineCol(offset int) (int, int) {
	if offset < 0 {
		offset = 0
	}
	if offset > len(li.raw) {
		offset = len(li.raw)
	}
	// Find largest line >= 1 such that lineStarts[line] <= offset.
	line := sort.Search(len(li.lineStarts)-1, func(i int) bool {
		return li.lineStarts[i+1] > offset
	})
	if line < 1 {
		line = 1
	}
	col := offset - li.lineStarts[line] + 1
	return line, col
}

// runeColToByteCol converts a 1-based line and 1-based rune column (as reported by yaml.v3)
// into a 1-based UTF-8 byte column.
func (li *lineIndex) runeColToByteCol(line, runeCol int) int {
	if line < 1 || line >= len(li.lineStarts) || runeCol <= 1 {
		if runeCol <= 0 {
			return 0
		}
		return 1
	}
	start := li.lineStarts[line]
	pos := start
	for r := 1; r < runeCol && pos < len(li.raw); r++ {
		if li.raw[pos] == '\n' {
			break
		}
		_, size := utf8.DecodeRune(li.raw[pos:])
		pos += size
	}
	return pos - start + 1
}

// lineByteOffset returns the 0-based byte offset for a 1-based line and 1-based UTF-8 byte column.
func (li *lineIndex) lineByteOffset(line, byteCol int) int {
	if line < 1 || line >= len(li.lineStarts) {
		return 0
	}
	off := li.lineStarts[line] + byteCol - 1
	if off < 0 {
		return 0
	}
	if off > len(li.raw) {
		return len(li.raw)
	}
	return off
}

// validateUTF8 checks that raw contains only valid UTF-8 sequences.
// On failure it returns the 1-based line and 1-based byte column of the first invalid byte.
func validateUTF8(raw []byte) (int, int, error) {
	line, col := 1, 1
	for i := 0; i < len(raw); {
		b := raw[i]
		if b < utf8.RuneSelf {
			if b == '\n' {
				line++
				col = 1
			} else {
				col++
			}
			i++
			continue
		}
		r, size := utf8.DecodeRune(raw[i:])
		if r == utf8.RuneError && size == 1 {
			return line, col, fmt.Errorf("invalid UTF-8 byte 0x%02x", b)
		}
		col += size
		i += size
	}
	return 0, 0, nil
}
