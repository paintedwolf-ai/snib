package data

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/paintedwolf-ai/snib"
	"gopkg.in/yaml.v3"
)

// parseYAML parses a single YAML document within snib's portable YAML subset.
//
// Portable YAML subset refusals (enforced identically in Go and TypeScript):
//   - Leading UTF-8 BOM (0xEF 0xBB 0xBF) is rejected at 1:1 (matching JSON).
//   - Standalone CR (\r not followed by \n) and raw Unicode line separators
//     U+0085 (NEL), U+2028 (LS), and U+2029 (PS) are rejected at their exact
//     1-based (line, byteCol); escaped forms inside quoted strings are preserved.
//   - Raw C0 control characters (0x00-0x08, 0x0B, 0x0C, 0x0E-0x1F), DEL (0x7F),
//     and raw C1 control characters (U+0080-U+009F) are rejected at their exact
//     1-based (line, byteCol); escaped forms are preserved.
//   - YAML directives (%YAML, %TAG, or unknown %... directives in the document
//     prolog) are rejected at (line, 1).
//   - Ambiguous flow plain scalars ending with ':' before ',', ']', or '}'
//     (e.g. {a:, b: x} or [a:]) are rejected; spaced forms like {a: , b: x}
//     are accepted.
//   - Non-portable double-quoted escapes \/ and \' are rejected at the escape's
//     1-based (line, byteCol).
//   - Multiple documents, aliases, anchors, explicit or bare '!' tags, merge
//     keys, duplicate keys, non-scalar mapping keys, and unpaired UTF-16
//     surrogate escapes are rejected.
//
// Known limit: error sites for malformed YAML syntax can differ between Go
// (yaml.v3 does not report column numbers and may omit line numbers) and
// TypeScript (yaml).
func checkPortableYAMLPrologAndChars(file string, raw []byte, li *lineIndex) error {
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		return &snib.SiteError{
			File:    file,
			Line:    1,
			Column:  1,
			Message: "UTF-8 BOM is not allowed in YAML",
		}
	}

	for i := 0; i < len(raw); {
		b := raw[i]
		if b < utf8.RuneSelf {
			if b == '\r' {
				if i+1 >= len(raw) || raw[i+1] != '\n' {
					line, col := li.offsetToLineCol(i)
					return &snib.SiteError{
						File:    file,
						Line:    line,
						Column:  col,
						Message: "standalone CR line break is not allowed in YAML",
					}
				}
			} else if (b < 0x20 && b != '\t' && b != '\n') || b == 0x7F {
				line, col := li.offsetToLineCol(i)
				return &snib.SiteError{
					File:    file,
					Line:    line,
					Column:  col,
					Message: fmt.Sprintf("raw control character U+%04X is not allowed in YAML", b),
				}
			}
			i++
			continue
		}
		r, size := utf8.DecodeRune(raw[i:])
		if r == 0x0085 || r == 0x2028 || r == 0x2029 {
			line, col := li.offsetToLineCol(i)
			return &snib.SiteError{
				File:    file,
				Line:    line,
				Column:  col,
				Message: fmt.Sprintf("raw Unicode line separator U+%04X is not allowed in YAML", r),
			}
		}
		if r >= 0x0080 && r <= 0x009F {
			line, col := li.offsetToLineCol(i)
			return &snib.SiteError{
				File:    file,
				Line:    line,
				Column:  col,
				Message: fmt.Sprintf("raw control character U+%04X is not allowed in YAML", r),
			}
		}
		i += size
	}

	// Reject any YAML directives (%YAML, %TAG, %...) in the document prolog.
	lineNo := 1
	for i := 0; i < len(raw); {
		lineEnd := i
		for lineEnd < len(raw) && raw[lineEnd] != '\n' {
			lineEnd++
		}
		line := raw[i:lineEnd]
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		if len(line) > 0 && line[0] == '%' {
			return &snib.SiteError{
				File:    file,
				Line:    lineNo,
				Column:  1,
				Message: "YAML directives are not allowed",
			}
		}
		trimmed := bytes.TrimLeft(line, " \t")
		if len(trimmed) > 0 && trimmed[0] != '#' {
			break
		}
		if lineEnd >= len(raw) {
			break
		}
		i = lineEnd + 1
		lineNo++
	}
	return nil
}

func parseYAML(file string, raw []byte, li *lineIndex) (*dataNode, error) {
	if err := checkPortableYAMLPrologAndChars(file, raw, li); err != nil {
		return nil, err
	}

	masked, hasMasked := maskDoubleQuotedEscapes(raw)

	// Parse masked bytes (exact same byte length and offsets as raw) to obtain
	// parser-confirmed node positions and double-quoted scalar spans.
	posDoc, err := decodeSingleYAMLDoc(file, masked)
	if err != nil {
		return nil, err
	}

	valDoc := posDoc
	if hasMasked || bytes.Contains(raw, []byte(`\'`)) {
		corrected, err := inspectAndRewriteDoubleQuoted(file, raw, li, posDoc.Content[0])
		if err != nil {
			return nil, err
		}
		if hasMasked {
			// Parse the corrected original bytes natively with yaml.v3 so single-quoted
			// literals, plain scalars, block scalars, and multiline double-quoted folds
			// are decoded by yaml.v3 itself without altering non-double-quoted text.
			valDoc, err = decodeSingleYAMLDoc(file, corrected)
			if err != nil {
				return nil, err
			}
		}
	}

	if err := checkNoYAMLAliases(file, li, posDoc.Content[0]); err != nil {
		return nil, err
	}
	return convertYAMLNode(file, raw, li, valDoc.Content[0], posDoc.Content[0], false)
}

func decodeSingleYAMLDoc(file string, src []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(src))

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
	return &doc1, nil
}

// maskDoubleQuotedEscapes replaces any \uD800..\uDFFF (6 bytes) with \u005F (6 bytes),
// any \U0000D800..\U0000DFFF (10 bytes) with \U0000005F (10 bytes), and any \/ (2 bytes)
// with \\ (2 bytes) in a scratch copy of raw so yaml.v3 can parse the AST with exact
// byte offsets, lines, and columns before parser-confirmed double-quoted validation.
func maskDoubleQuotedEscapes(raw []byte) ([]byte, bool) {
	if !bytes.Contains(raw, []byte(`\u`)) && !bytes.Contains(raw, []byte(`\U`)) && !bytes.Contains(raw, []byte(`\/`)) {
		return raw, false
	}
	var out []byte
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 >= len(raw) {
			continue
		}
		switch raw[i+1] {
		case '\\':
			i++
		case '/':
			if out == nil {
				out = append([]byte(nil), raw...)
			}
			out[i+1] = '\\'
			i++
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

type dqSpan struct {
	start int
	line  int
	col   int
}

func collectDoubleQuotedSpans(raw []byte, li *lineIndex, n *yaml.Node, out *[]dqSpan) {
	if n.Kind == yaml.ScalarNode && (n.Style&^yaml.TaggedStyle) == yaml.DoubleQuotedStyle {
		col := li.runeColToByteCol(n.Line, n.Column)
		off := li.lineByteOffset(n.Line, col)
		if off < len(raw) && raw[off] == '"' {
			*out = append(*out, dqSpan{start: off, line: n.Line, col: col})
		}
	}
	for _, child := range n.Content {
		collectDoubleQuotedSpans(raw, li, child, out)
	}
}

// inspectAndRewriteDoubleQuoted inspects ONLY parser-confirmed DoubleQuotedStyle
// spans in raw: non-portable \/ and \' escapes fail at the escape's raw (line, col),
// valid \uD800..\uDBFF\uDC00..\uDFFF pairs are rewritten to \U00XXXXXX for native
// yaml.v3 decoding, and unpaired surrogates fail at the scalar's raw (line, col).
// All bytes outside double-quoted spans remain untouched.
func inspectAndRewriteDoubleQuoted(file string, raw []byte, li *lineIndex, posRoot *yaml.Node) ([]byte, error) {
	var spans []dqSpan
	collectDoubleQuotedSpans(raw, li, posRoot, &spans)
	if len(spans) == 0 {
		return raw, nil
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })

	var out bytes.Buffer
	out.Grow(len(raw))
	cursor := 0

	for _, sp := range spans {
		if sp.start < cursor {
			continue
		}
		out.Write(raw[cursor:sp.start])
		// Opening '"'
		out.WriteByte('"')
		i := sp.start + 1
		for i < len(raw) {
			b := raw[i]
			if b == '"' {
				out.WriteByte('"')
				i++
				break
			}
			if b == '\\' && i+1 < len(raw) {
				esc := raw[i+1]
				if esc == '/' || esc == '\'' {
					escLine, escCol := li.offsetToLineCol(i)
					return nil, &snib.SiteError{
						File:    file,
						Line:    escLine,
						Column:  escCol,
						Message: fmt.Sprintf("escape sequence \\%c is not allowed in YAML", esc),
					}
				}
				if esc == 'u' && i+6 <= len(raw) {
					code, err := strconv.ParseUint(string(raw[i+2:i+6]), 16, 16)
					if err == nil {
						if code >= 0xD800 && code <= 0xDBFF {
							if i+12 <= len(raw) && raw[i+6] == '\\' && raw[i+7] == 'u' {
								low, lerr := strconv.ParseUint(string(raw[i+8:i+12]), 16, 16)
								if lerr == nil && low >= 0xDC00 && low <= 0xDFFF {
									cp := 0x10000 + ((code - 0xD800) << 10) + (low - 0xDC00)
									fmt.Fprintf(&out, "\\U%08X", cp)
									i += 12
									continue
								}
							}
							return nil, &snib.SiteError{
								File:    file,
								Line:    sp.line,
								Column:  sp.col,
								Message: fmt.Sprintf("unpaired high surrogate escape \\u%04X", code),
							}
						}
						if code >= 0xDC00 && code <= 0xDFFF {
							return nil, &snib.SiteError{
								File:    file,
								Line:    sp.line,
								Column:  sp.col,
								Message: fmt.Sprintf("unpaired low surrogate escape \\u%04X", code),
							}
						}
					}
				} else if esc == 'U' && i+10 <= len(raw) {
					code, err := strconv.ParseUint(string(raw[i+2:i+10]), 16, 32)
					if err == nil && code >= 0xD800 && code <= 0xDFFF {
						return nil, &snib.SiteError{
							File:    file,
							Line:    sp.line,
							Column:  sp.col,
							Message: fmt.Sprintf("surrogate code point escape \\U%08X", code),
						}
					}
				}
				// Copy backslash + escaped byte verbatim (so \\uD800 stays literal).
				out.WriteByte(raw[i])
				out.WriteByte(raw[i+1])
				i += 2
				continue
			}
			out.WriteByte(b)
			i++
		}
		cursor = i
	}
	out.Write(raw[cursor:])
	return out.Bytes(), nil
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

func convertYAMLNode(file string, raw []byte, li *lineIndex, valN, posN *yaml.Node, inFlow bool) (*dataNode, error) {
	line := posN.Line
	col := li.runeColToByteCol(line, posN.Column)

	if valN.Kind == yaml.AliasNode {
		return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: "YAML aliases are not allowed"}
	}
	if valN.Anchor != "" {
		return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: "YAML anchors are not allowed"}
	}
	// yaml.v3 sets TaggedStyle for explicit tags like !!str / !custom, and for a
	// bare non-specific tag "!" (e.g. "k: ! bar") it clears TaggedStyle while
	// leaving the parser position at the "!" byte itself.
	off := li.lineByteOffset(line, col)
	if valN.Style&yaml.TaggedStyle != 0 || valN.Tag == "!" || (off < len(raw) && raw[off] == '!') {
		return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: "YAML explicit tags are not allowed"}
	}

	switch valN.Kind {
	case yaml.MappingNode:
		nodeFlow := inFlow || (valN.Style&yaml.FlowStyle != 0)
		node := &dataNode{kind: nodeMapping, line: line, col: col}
		seen := map[string]bool{}
		for i := 0; i+1 < len(valN.Content); i += 2 {
			kVal := valN.Content[i]
			vVal := valN.Content[i+1]
			kPos := posN.Content[i]
			vPos := posN.Content[i+1]
			kLine := kPos.Line
			kCol := li.runeColToByteCol(kLine, kPos.Column)
			if kVal.Kind == yaml.ScalarNode && kVal.Style == 0 && (kVal.Tag == "!!merge" || kVal.Value == "<<") {
				return nil, &snib.SiteError{File: file, Line: kLine, Column: kCol, Message: "YAML merge keys are not allowed"}
			}
			kNode, err := convertYAMLNode(file, raw, li, kVal, kPos, nodeFlow)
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
			vNode, err := convertYAMLNode(file, raw, li, vVal, vPos, nodeFlow)
			if err != nil {
				return nil, err
			}
			// For a flow mapping key with no ':' value separator (e.g. {a}),
			// align the synthetic empty value's site with the key's site.
			if nodeFlow && vVal.Kind == yaml.ScalarNode && vVal.Style == 0 && vVal.Value == "" {
				kOff := li.lineByteOffset(kLine, kCol)
				vOff := li.lineByteOffset(vNode.line, vNode.col)
				if vOff >= kOff && vOff <= len(raw) && !bytes.ContainsRune(raw[kOff:vOff], ':') {
					vNode.line = kLine
					vNode.col = kCol
				}
			}
			node.entries = append(node.entries, mapEntry{key: kNode, val: vNode})
		}
		return node, nil

	case yaml.SequenceNode:
		nodeFlow := inFlow || (valN.Style&yaml.FlowStyle != 0)
		node := &dataNode{kind: nodeSequence, line: line, col: col}
		for i, elem := range valN.Content {
			child, err := convertYAMLNode(file, raw, li, elem, posN.Content[i], nodeFlow)
			if err != nil {
				return nil, err
			}
			node.elems = append(node.elems, child)
		}
		return node, nil

	case yaml.ScalarNode:
		style := valN.Style &^ yaml.TaggedStyle
		isDoubleQuoted := style == yaml.DoubleQuotedStyle
		isSingleQuoted := style == yaml.SingleQuotedStyle
		isPlain := style == 0

		if inFlow && isPlain && strings.HasSuffix(valN.Value, ":") {
			return nil, &snib.SiteError{
				File:    file,
				Line:    line,
				Column:  col,
				Message: fmt.Sprintf("ambiguous flow plain scalar %q ending with ':' is not allowed", valN.Value),
			}
		}

		isNull := isPlain && isYAMLNull(valN.Value)
		isString := isDoubleQuoted || isSingleQuoted || (isPlain && isValidYAMLPlainString(valN.Value))
		return &dataNode{
			kind:        nodeScalar,
			line:        line,
			col:         col,
			value:       valN.Value,
			isString:    isString,
			isNull:      isNull,
			plainScalar: isPlain,
		}, nil

	default:
		return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: fmt.Sprintf("unsupported YAML node kind %v", valN.Kind)}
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
