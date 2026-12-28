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

func parseYAML(file string, raw []byte, li *lineIndex) (*dataNode, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))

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
	return convertYAMLNode(file, raw, li, doc1.Content[0])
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

func convertYAMLNode(file string, raw []byte, li *lineIndex, n *yaml.Node) (*dataNode, error) {
	line := n.Line
	col := li.runeColToByteCol(line, n.Column)

	if n.Kind == yaml.AliasNode {
		return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: "YAML aliases are not allowed"}
	}
	if n.Anchor != "" {
		aCol := findPrefixBefore(raw, li, line, col, '&')
		return nil, &snib.SiteError{File: file, Line: line, Column: aCol, Message: "YAML anchors are not allowed"}
	}
	if n.Style&yaml.TaggedStyle != 0 {
		tCol := findPrefixBefore(raw, li, line, col, '!')
		return nil, &snib.SiteError{File: file, Line: line, Column: tCol, Message: "YAML explicit tags are not allowed"}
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
			kNode, err := convertYAMLNode(file, raw, li, kRaw)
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
			vNode, err := convertYAMLNode(file, raw, li, vRaw)
			if err != nil {
				return nil, err
			}
			node.entries = append(node.entries, mapEntry{key: kNode, val: vNode})
		}
		return node, nil

	case yaml.SequenceNode:
		node := &dataNode{kind: nodeSequence, line: line, col: col}
		for _, elem := range n.Content {
			child, err := convertYAMLNode(file, raw, li, elem)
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

		if isDoubleQuoted {
			off := li.lineByteOffset(line, col)
			if err := checkYAMLDoubleQuotedSurrogates(raw[off:]); err != nil {
				return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: err.Error()}
			}
		}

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

// findPrefixBefore locates the 1-based byte column of a token prefix ('&' for anchor or '!' for tag)
// immediately preceding the node value on the same line, falling back to col.
func findPrefixBefore(raw []byte, li *lineIndex, line, col int, marker byte) int {
	if line < 1 || line >= len(li.lineStarts) {
		return col
	}
	lineStart := li.lineStarts[line]
	nodeOff := li.lineByteOffset(line, col)
	if nodeOff < lineStart {
		return col
	}
	// If already at marker, return col.
	if nodeOff < len(raw) && raw[nodeOff] == marker {
		return col
	}
	// Walk backward on the same line to find the marker token before the value.
	i := nodeOff - 1
	// Skip spaces between anchor/tag and value.
	for i >= lineStart && (raw[i] == ' ' || raw[i] == '\t') {
		i--
	}
	// Walk backward over the anchor/tag name.
	for i >= lineStart && raw[i] != ' ' && raw[i] != '\t' && raw[i] != ':' && raw[i] != '-' && raw[i] != '[' && raw[i] != '{' && raw[i] != ',' {
		if raw[i] == marker {
			// For '!!str', keep walking back to the first '!'.
			for i > lineStart && raw[i-1] == marker {
				i--
			}
			return i - lineStart + 1
		}
		i--
	}
	return col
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

// checkYAMLDoubleQuotedSurrogates scans a double-quoted YAML scalar starting at raw[0] == '"'
// and rejects any unpaired UTF-16 surrogate escape (\uD800..\uDFFF or \U0000D800..\U0000DFFF).
func checkYAMLDoubleQuotedSurrogates(raw []byte) error {
	if len(raw) < 2 || raw[0] != '"' {
		return nil
	}
	for i := 1; i < len(raw); i++ {
		if raw[i] == '"' {
			return nil
		}
		if raw[i] != '\\' {
			continue
		}
		i++
		if i >= len(raw) {
			return nil
		}
		switch raw[i] {
		case 'u':
			if i+4 >= len(raw) {
				return fmt.Errorf("incomplete unicode escape")
			}
			code, err := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
			if err != nil {
				return fmt.Errorf("invalid unicode escape")
			}
			i += 4
			if code >= 0xD800 && code <= 0xDBFF {
				if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
					return fmt.Errorf("unpaired high surrogate escape \\u%04X", code)
				}
				low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
				if err != nil || low < 0xDC00 || low > 0xDFFF {
					return fmt.Errorf("unpaired high surrogate escape \\u%04X", code)
				}
				i += 6
			} else if code >= 0xDC00 && code <= 0xDFFF {
				return fmt.Errorf("unpaired low surrogate escape \\u%04X", code)
			}
		case 'U':
			if i+8 >= len(raw) {
				return fmt.Errorf("incomplete unicode escape")
			}
			code, err := strconv.ParseUint(string(raw[i+1:i+9]), 16, 32)
			if err != nil {
				return fmt.Errorf("invalid unicode escape")
			}
			i += 8
			if code >= 0xD800 && code <= 0xDFFF {
				return fmt.Errorf("surrogate code point escape \\U%08X", code)
			}
		}
	}
	return nil
}
