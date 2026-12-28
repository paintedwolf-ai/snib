package data

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/paintedwolf-ai/snib"
	"gopkg.in/yaml.v3"
)

func parseYAML(file string, raw []byte, li *lineIndex) (*dataNode, error) {
	masked, hasMasked := maskSurrogateEscapes(raw)

	dec := yaml.NewDecoder(bytes.NewReader(masked))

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
	if err := checkNoYAMLAliases(file, li, doc1.Content[0]); err != nil {
		return nil, err
	}
	return convertYAMLNode(file, raw, li, hasMasked, doc1.Content[0])
}

// maskSurrogateEscapes replaces any \uD800..\uDFFF (6 bytes) with \u005F (6 bytes)
// and any \U0000D800..\U0000DFFF (10 bytes) with \U0000005F (10 bytes) in a scratch
// copy of raw so yaml.v3 can parse the full document AST with exact byte offsets,
// lines, and columns preserved. Actual double-quoted scalars are then decoded from
// the original raw bytes using yaml.v3's parser-derived positions.
func maskSurrogateEscapes(raw []byte) ([]byte, bool) {
	if !bytes.Contains(raw, []byte(`\u`)) && !bytes.Contains(raw, []byte(`\U`)) {
		return raw, false
	}
	var out []byte
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 >= len(raw) {
			continue
		}
		switch raw[i+1] {
		case 'u':
			if i+6 <= len(raw) {
				if code, err := strconv.ParseUint(string(raw[i+2:i+6]), 16, 16); err == nil && code >= 0xD800 && code <= 0xDFFF {
					if out == nil {
						out = append([]byte(nil), raw...)
					}
					copy(out[i:i+6], `\u005F`)
					i += 5
				}
			}
		case 'U':
			if i+10 <= len(raw) {
				if code, err := strconv.ParseUint(string(raw[i+2:i+10]), 16, 32); err == nil && code >= 0xD800 && code <= 0xDFFF {
					if out == nil {
						out = append([]byte(nil), raw...)
					}
					copy(out[i:i+10], `\U0000005F`)
					i += 9
				}
			}
		}
	}
	if out == nil {
		return raw, false
	}
	return out, true
}

func checkNoYAMLAliases(file string, li *lineIndex, n *yaml.Node) error {
	if n.Kind == yaml.AliasNode {
		col := li.runeColToByteCol(n.Line, n.Column)
		return &snib.SiteError{File: file, Line: n.Line, Column: col, Message: "YAML aliases are not allowed"}
	}
	for _, child := range n.Content {
		if err := checkNoYAMLAliases(file, li, child); err != nil {
			return err
		}
	}
	return nil
}

func convertYAMLNode(file string, raw []byte, li *lineIndex, hasMasked bool, n *yaml.Node) (*dataNode, error) {
	line := n.Line
	col := li.runeColToByteCol(line, n.Column)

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
			kCol := li.runeColToByteCol(kLine, kRaw.Column)
			if kRaw.Kind == yaml.ScalarNode && kRaw.Style == 0 && (kRaw.Tag == "!!merge" || kRaw.Value == "<<") {
				return nil, &snib.SiteError{File: file, Line: kLine, Column: kCol, Message: "YAML merge keys are not allowed"}
			}
			kNode, err := convertYAMLNode(file, raw, li, hasMasked, kRaw)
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
			vNode, err := convertYAMLNode(file, raw, li, hasMasked, vRaw)
			if err != nil {
				return nil, err
			}
			node.entries = append(node.entries, mapEntry{key: kNode, val: vNode})
		}
		return node, nil

	case yaml.SequenceNode:
		node := &dataNode{kind: nodeSequence, line: line, col: col}
		for _, elem := range n.Content {
			child, err := convertYAMLNode(file, raw, li, hasMasked, elem)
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

		val := n.Value
		if hasMasked && isDoubleQuoted && off < len(raw) && raw[off] == '"' {
			decoded, err := decodeYAMLDoubleQuoted(raw[off:])
			if err != nil {
				return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: err.Error()}
			}
			val = decoded
		}

		isNull := isPlain && isYAMLNull(val)
		isString := isDoubleQuoted || isSingleQuoted || (isPlain && isValidYAMLPlainString(val))
		return &dataNode{
			kind:        nodeScalar,
			line:        line,
			col:         col,
			value:       val,
			isString:    isString,
			isNull:      isNull,
			plainScalar: isPlain,
		}, nil

	default:
		return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: fmt.Sprintf("unsupported YAML node kind %v", n.Kind)}
	}
}

// decodeYAMLDoubleQuoted decodes a YAML double-quoted scalar starting at raw[0] == '"'
// from the original source bytes, supporting UTF-16 surrogate pairs (\uD800..\uDBFF\uDC00..\uDFFF)
// and rejecting unpaired surrogate escapes.
func decodeYAMLDoubleQuoted(raw []byte) (string, error) {
	if len(raw) < 2 || raw[0] != '"' {
		return "", fmt.Errorf("invalid double-quoted YAML scalar")
	}
	var b strings.Builder
	for i := 1; i < len(raw); {
		ch := raw[i]
		if ch == '"' {
			return b.String(), nil
		}
		if ch == '\\' {
			i++
			if i >= len(raw) {
				return "", fmt.Errorf("unterminated escape in YAML string")
			}
			switch raw[i] {
			case '0':
				b.WriteByte(0)
				i++
			case 'a':
				b.WriteByte('\a')
				i++
			case 'b':
				b.WriteByte('\b')
				i++
			case 't', '\t':
				b.WriteByte('\t')
				i++
			case 'n':
				b.WriteByte('\n')
				i++
			case 'v':
				b.WriteByte('\v')
				i++
			case 'f':
				b.WriteByte('\f')
				i++
			case 'r':
				b.WriteByte('\r')
				i++
			case 'e':
				b.WriteByte(0x1b)
				i++
			case ' ':
				b.WriteByte(' ')
				i++
			case '"':
				b.WriteByte('"')
				i++
			case '/':
				b.WriteByte('/')
				i++
			case '\\':
				b.WriteByte('\\')
				i++
			case 'N':
				b.WriteRune(0x85)
				i++
			case '_':
				b.WriteRune(0xA0)
				i++
			case 'L':
				b.WriteRune(0x2028)
				i++
			case 'P':
				b.WriteRune(0x2029)
				i++
			case 'x':
				if i+3 > len(raw) {
					return "", fmt.Errorf("incomplete \\x escape in YAML string")
				}
				code, err := strconv.ParseUint(string(raw[i+1:i+3]), 16, 8)
				if err != nil {
					return "", fmt.Errorf("invalid \\x escape in YAML string")
				}
				b.WriteRune(rune(code))
				i += 3
			case 'u':
				if i+5 > len(raw) {
					return "", fmt.Errorf("incomplete \\u escape in YAML string")
				}
				code, err := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
				if err != nil {
					return "", fmt.Errorf("invalid \\u escape in YAML string")
				}
				i += 5
				if code >= 0xD800 && code <= 0xDBFF {
					if i+6 > len(raw) || raw[i] != '\\' || raw[i+1] != 'u' {
						return "", fmt.Errorf("unpaired high surrogate escape \\u%04X", code)
					}
					low, err := strconv.ParseUint(string(raw[i+2:i+6]), 16, 16)
					if err != nil || low < 0xDC00 || low > 0xDFFF {
						return "", fmt.Errorf("unpaired high surrogate escape \\u%04X", code)
					}
					cp := rune(0x10000 + ((code - 0xD800) << 10) + (low - 0xDC00))
					b.WriteRune(cp)
					i += 6
				} else if code >= 0xDC00 && code <= 0xDFFF {
					return "", fmt.Errorf("unpaired low surrogate escape \\u%04X", code)
				} else {
					b.WriteRune(rune(code))
				}
			case 'U':
				if i+9 > len(raw) {
					return "", fmt.Errorf("incomplete \\U escape in YAML string")
				}
				code, err := strconv.ParseUint(string(raw[i+1:i+9]), 16, 32)
				if err != nil {
					return "", fmt.Errorf("invalid \\U escape in YAML string")
				}
				if code >= 0xD800 && code <= 0xDFFF {
					return "", fmt.Errorf("surrogate code point escape \\U%08X", code)
				}
				if code > utf8.MaxRune {
					return "", fmt.Errorf("out-of-range unicode escape \\U%08X", code)
				}
				b.WriteRune(rune(code))
				i += 9
			case '\r', '\n':
				// Escaped line break: skip newline and leading indentation.
				if raw[i] == '\r' && i+1 < len(raw) && raw[i+1] == '\n' {
					i += 2
				} else {
					i++
				}
				for i < len(raw) && (raw[i] == ' ' || raw[i] == '\t') {
					i++
				}
			default:
				return "", fmt.Errorf("invalid escape sequence \\%c in YAML string", raw[i])
			}
			continue
		}
		if ch == '\r' || ch == '\n' {
			// YAML double-quoted line folding: trim trailing spaces before newline,
			// fold single newline to space, multiple newlines to (n-1) newlines.
			s := b.String()
			trimmed := strings.TrimRight(s, " \t")
			if len(trimmed) != len(s) {
				b.Reset()
				b.WriteString(trimmed)
			}
			newlines := 0
			for i < len(raw) && (raw[i] == '\r' || raw[i] == '\n' || raw[i] == ' ' || raw[i] == '\t') {
				if raw[i] == '\r' {
					if i+1 < len(raw) && raw[i+1] == '\n' {
						i += 2
					} else {
						i++
					}
					newlines++
				} else if raw[i] == '\n' {
					i++
					newlines++
				} else {
					i++
				}
			}
			if newlines == 1 {
				b.WriteByte(' ')
			} else {
				for k := 1; k < newlines; k++ {
					b.WriteByte('\n')
				}
			}
			continue
		}
		r, size := utf8.DecodeRune(raw[i:])
		b.WriteRune(r)
		i += size
	}
	return "", fmt.Errorf("unterminated double-quoted YAML scalar")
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
