package data

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/paintedwolf-ai/snib"
	"gopkg.in/yaml.v3"
)

type colDelta struct {
	line        int
	normRuneCol int // 1-based rune column in normalized text where delta begins
	delta       int // runes to add to map normalized rune col back to raw rune col
}

func parseYAML(file string, raw []byte, li *lineIndex) (*dataNode, error) {
	norm, deltas, err := preprocessYAMLSurrogates(file, raw, li)
	if err != nil {
		return nil, err
	}

	dec := yaml.NewDecoder(bytes.NewReader(norm))

	var doc1 yaml.Node
	if err := dec.Decode(&doc1); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, &snib.SiteError{File: file, Message: "empty YAML document"}
		}
		return nil, &snib.SiteError{File: file, Message: fmt.Sprintf("invalid YAML: %v", err)}
	}

	var doc2 yaml.Node
	if err := dec.Decode(&doc2); !errors.Is(err, io.EOF) {
		return nil, &snib.SiteError{File: file, Message: "multiple YAML documents are not allowed"}
	}

	if doc1.Kind != yaml.DocumentNode || len(doc1.Content) == 0 {
		return nil, &snib.SiteError{File: file, Message: "empty YAML document"}
	}
	if err := checkNoYAMLAliases(file, li, deltas, doc1.Content[0]); err != nil {
		return nil, err
	}
	return convertYAMLNode(file, raw, li, deltas, doc1.Content[0])
}

func adjustRuneCol(line, normCol int, deltas []colDelta) int {
	col := normCol
	for _, d := range deltas {
		if d.line == line && normCol >= d.normRuneCol {
			col += d.delta
		}
	}
	return col
}

func checkNoYAMLAliases(file string, li *lineIndex, deltas []colDelta, n *yaml.Node) error {
	if n.Kind == yaml.AliasNode {
		col := li.runeColToByteCol(n.Line, adjustRuneCol(n.Line, n.Column, deltas))
		return &snib.SiteError{File: file, Line: n.Line, Column: col, Message: "YAML aliases are not allowed"}
	}
	for _, child := range n.Content {
		if err := checkNoYAMLAliases(file, li, deltas, child); err != nil {
			return err
		}
	}
	return nil
}

func convertYAMLNode(file string, raw []byte, li *lineIndex, deltas []colDelta, n *yaml.Node) (*dataNode, error) {
	line := n.Line
	col := li.runeColToByteCol(line, adjustRuneCol(line, n.Column, deltas))

	if n.Kind == yaml.AliasNode {
		return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: "YAML aliases are not allowed"}
	}
	if n.Anchor != "" {
		return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: "YAML anchors are not allowed"}
	}
	// yaml.v3 sets TaggedStyle for explicit tags like !!str / !custom, and for a
	// bare non-specific tag "!" (e.g. "k: ! bar") it clears TaggedStyle while
	// leaving the parser position at the "!" byte itself.
	off := li.lineByteOffset(line, col)
	if n.Style&yaml.TaggedStyle != 0 || n.Tag == "!" || (off < len(raw) && raw[off] == '!') {
		return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: "YAML explicit tags are not allowed"}
	}

	switch n.Kind {
	case yaml.MappingNode:
		node := &dataNode{kind: nodeMapping, line: line, col: col}
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			kRaw := n.Content[i]
			vRaw := n.Content[i+1]
			kLine := kRaw.Line
			kCol := li.runeColToByteCol(kLine, adjustRuneCol(kLine, kRaw.Column, deltas))
			if kRaw.Kind == yaml.ScalarNode && kRaw.Style == 0 && (kRaw.Tag == "!!merge" || kRaw.Value == "<<") {
				return nil, &snib.SiteError{File: file, Line: kLine, Column: kCol, Message: "YAML merge keys are not allowed"}
			}
			kNode, err := convertYAMLNode(file, raw, li, deltas, kRaw)
			if err != nil {
				return nil, err
			}
			if kNode.kind != nodeScalar {
				return nil, &snib.SiteError{File: file, Line: kLine, Column: kCol, Message: "non-scalar YAML mapping key is not allowed"}
			}
			if seen[kNode.value] {
				return nil, &snib.SiteError{File: file, Line: kLine, Column: kCol, Message: fmt.Sprintf("duplicate YAML key %q", kNode.value)}
			}
			seen[kNode.value] = true
			vNode, err := convertYAMLNode(file, raw, li, deltas, vRaw)
			if err != nil {
				return nil, err
			}
			node.entries = append(node.entries, mapEntry{key: kNode, val: vNode})
		}
		return node, nil

	case yaml.SequenceNode:
		node := &dataNode{kind: nodeSequence, line: line, col: col}
		for _, elem := range n.Content {
			child, err := convertYAMLNode(file, raw, li, deltas, elem)
			if err != nil {
				return nil, err
			}
			node.elems = append(node.elems, child)
		}
		return node, nil

	case yaml.ScalarNode:
		style := n.Style &^ yaml.TaggedStyle
		isDoubleQuoted := style == yaml.DoubleQuotedStyle
		isSingleQuoted := style == yaml.SingleQuotedStyle
		isPlain := style == 0

		isNull := isPlain && isYAMLNull(n.Value)
		isString := isDoubleQuoted || isSingleQuoted || (isPlain && isValidYAMLPlainString(n.Value))
		return &dataNode{
			kind:        nodeScalar,
			line:        line,
			col:         col,
			value:       n.Value,
			isString:    isString,
			isNull:      isNull,
			plainScalar: isPlain,
		}, nil

	default:
		return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: fmt.Sprintf("unsupported YAML node kind %v", n.Kind)}
	}
}

func isYAMLNull(s string) bool {
	return s == "" || s == "~" || strings.EqualFold(s, "null")
}

// isValidYAMLPlainString implements the plan's text-based string rule:
// matches ^[A-Za-z_][A-Za-z0-9_./:-]*$ and is not null, true, false, yes, no, on, off, or ~ in any case.
func isValidYAMLPlainString(s string) bool {
	if len(s) == 0 {
		return false
	}
	c0 := s[0]
	if !((c0 >= 'A' && c0 <= 'Z') || (c0 >= 'a' && c0 <= 'z') || c0 == '_') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '.' || c == '/' || c == ':' || c == '-'
		if !ok {
			return false
		}
	}
	switch strings.ToLower(s) {
	case "null", "true", "false", "yes", "no", "on", "off", "~":
		return false
	}
	return true
}

// preprocessYAMLSurrogates validates double-quoted YAML unicode escapes before
// yaml.v3 parses them:
//   - Valid UTF-16 surrogate pairs (\uD800..\uDBFF\uDC00..\uDFFF) are rewritten
//     to 32-bit \U00XXXXXX escapes so yaml.v3 decodes them to one character.
//   - Unpaired surrogate escapes (\uD800..\uDFFF or \U0000D800..\U0000DFFF) fail
//     at the string's exact (line, byteCol) instead of becoming U+FFFD.
func preprocessYAMLSurrogates(file string, raw []byte, li *lineIndex) ([]byte, []colDelta, error) {
	if !bytes.Contains(raw, []byte(`\u`)) && !bytes.Contains(raw, []byte(`\U`)) {
		return raw, nil, nil
	}

	var out bytes.Buffer
	out.Grow(len(raw))
	var deltas []colDelta

	inSingle := false
	inDouble := false
	strLine, strCol := 0, 0
	curLine := 1
	normRuneCol := 1

	for i := 0; i < len(raw); {
		b := raw[i]

		if !inSingle && !inDouble {
			// Skip YAML comments (# preceded by start-of-line or whitespace).
			if b == '#' && (i == 0 || raw[i-1] == ' ' || raw[i-1] == '\t' || raw[i-1] == '\n' || raw[i-1] == '\r') {
				for i < len(raw) && raw[i] != '\n' {
					out.WriteByte(raw[i])
					i++
				}
				continue
			}
			if b == '\'' {
				inSingle = true
				out.WriteByte(b)
				normRuneCol++
				i++
				continue
			}
			if b == '"' {
				inDouble = true
				strLine, strCol = li.offsetToLineCol(i)
				out.WriteByte(b)
				normRuneCol++
				i++
				continue
			}
			out.WriteByte(b)
			if b == '\n' {
				curLine++
				normRuneCol = 1
			} else if (b & 0xc0) != 0x80 {
				normRuneCol++
			}
			i++
			continue
		}

		if inSingle {
			out.WriteByte(b)
			if b == '\n' {
				curLine++
				normRuneCol = 1
			} else if (b & 0xc0) != 0x80 {
				normRuneCol++
			}
			i++
			if b == '\'' {
				if i < len(raw) && raw[i] == '\'' {
					out.WriteByte(raw[i])
					normRuneCol++
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}

		// Inside double-quoted string.
		if b == '"' {
			inDouble = false
			out.WriteByte(b)
			normRuneCol++
			i++
			continue
		}
		if b == '\\' && i+1 < len(raw) {
			esc := raw[i+1]
			if esc == 'u' && i+6 <= len(raw) {
				code, err := strconv.ParseUint(string(raw[i+2:i+6]), 16, 16)
				if err == nil {
					if code >= 0xD800 && code <= 0xDBFF {
						if i+12 <= len(raw) && raw[i+6] == '\\' && raw[i+7] == 'u' {
							low, lerr := strconv.ParseUint(string(raw[i+8:i+12]), 16, 16)
							if lerr == nil && low >= 0xDC00 && low <= 0xDFFF {
								cp := 0x10000 + ((code - 0xD800) << 10) + (low - 0xDC00)
								fmt.Fprintf(&out, "\\U%08X", cp)
								normRuneCol += 10
								deltas = append(deltas, colDelta{
									line:        curLine,
									normRuneCol: normRuneCol,
									delta:       2,
								})
								i += 12
								continue
							}
						}
						return nil, nil, &snib.SiteError{
							File:    file,
							Line:    strLine,
							Column:  strCol,
							Message: fmt.Sprintf("unpaired high surrogate escape \\u%04X", code),
						}
					}
					if code >= 0xDC00 && code <= 0xDFFF {
						return nil, nil, &snib.SiteError{
							File:    file,
							Line:    strLine,
							Column:  strCol,
							Message: fmt.Sprintf("unpaired low surrogate escape \\u%04X", code),
						}
					}
				}
			} else if esc == 'U' && i+10 <= len(raw) {
				code, err := strconv.ParseUint(string(raw[i+2:i+10]), 16, 32)
				if err == nil && code >= 0xD800 && code <= 0xDFFF {
					return nil, nil, &snib.SiteError{
						File:    file,
						Line:    strLine,
						Column:  strCol,
						Message: fmt.Sprintf("surrogate code point escape \\U%08X", code),
					}
				}
			}
			// Copy backslash + escaped byte verbatim.
			out.WriteByte(raw[i])
			out.WriteByte(raw[i+1])
			if esc == '\n' {
				curLine++
				normRuneCol = 1
			} else {
				normRuneCol += 2
			}
			i += 2
			continue
		}

		out.WriteByte(b)
		if b == '\n' {
			curLine++
			normRuneCol = 1
		} else if (b & 0xc0) != 0x80 {
			normRuneCol++
		}
		i++
	}

	return out.Bytes(), deltas, nil
}
