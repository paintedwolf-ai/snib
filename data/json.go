package data

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/paintedwolf-ai/snib"
)

func parseJSON(file string, raw []byte, li *lineIndex) (*dataNode, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	root, err := readJSONValue(file, raw, li, dec, 0)
	if err != nil {
		return nil, err
	}

	// Reject any trailing content after the top-level JSON value.
	after := int(dec.InputOffset())
	tok, err := dec.Token()
	if errors.Is(err, io.EOF) {
		return root, nil
	}
	trailOff := skipJSONSpace(raw, after)
	line, col := li.offsetToLineCol(trailOff)
	if err != nil {
		return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: fmt.Sprintf("trailing JSON content: %v", err)}
	}
	return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: fmt.Sprintf("unexpected trailing JSON token %v", tok)}
}

func skipJSONSpace(raw []byte, pos int) int {
	for pos < len(raw) {
		switch raw[pos] {
		case ' ', '\t', '\n', '\r':
			pos++
		default:
			return pos
		}
	}
	return pos
}

func skipJSONSep(raw []byte, pos int) int {
	for pos < len(raw) {
		switch raw[pos] {
		case ' ', '\t', '\n', '\r', ',', ':':
			pos++
		default:
			return pos
		}
	}
	return pos
}

func readJSONValue(file string, raw []byte, li *lineIndex, dec *json.Decoder, hint int) (*dataNode, error) {
	start := skipJSONSep(raw, hint)
	tok, err := dec.Token()
	if err != nil {
		line, col := li.offsetToLineCol(start)
		return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: fmt.Sprintf("invalid JSON: %v", err)}
	}
	return buildJSONNode(file, raw, li, dec, tok, start, int(dec.InputOffset()))
}

func buildJSONNode(file string, raw []byte, li *lineIndex, dec *json.Decoder, tok json.Token, start, end int) (*dataNode, error) {
	line, col := li.offsetToLineCol(start)
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			node := &dataNode{kind: nodeMapping, line: line, col: col}
			seen := map[string]bool{}
			for dec.More() {
				keyStart := skipJSONSep(raw, int(dec.InputOffset()))
				ktok, err := dec.Token()
				if err != nil {
					kline, kcol := li.offsetToLineCol(keyStart)
					return nil, &snib.SiteError{File: file, Line: kline, Column: kcol, Message: fmt.Sprintf("invalid JSON object key: %v", err)}
				}
				keyEnd := int(dec.InputOffset())
				kline, kcol := li.offsetToLineCol(keyStart)
				keyStr, ok := ktok.(string)
				if !ok {
					return nil, &snib.SiteError{File: file, Line: kline, Column: kcol, Message: "JSON object key must be a string"}
				}
				if err := checkJSONStringSurrogates(raw[keyStart:keyEnd]); err != nil {
					return nil, &snib.SiteError{File: file, Line: kline, Column: kcol, Message: err.Error()}
				}
				if seen[keyStr] {
					return nil, &snib.SiteError{File: file, Line: kline, Column: kcol, Message: fmt.Sprintf("duplicate JSON key %q", keyStr)}
				}
				seen[keyStr] = true
				keyNode := &dataNode{
					kind:     nodeScalar,
					line:     kline,
					col:      kcol,
					value:    keyStr,
					isString: true,
				}
				valNode, err := readJSONValue(file, raw, li, dec, keyEnd)
				if err != nil {
					return nil, err
				}
				node.entries = append(node.entries, mapEntry{key: keyNode, val: valNode})
			}
			// Consume closing '}'.
			closeStart := skipJSONSpace(raw, int(dec.InputOffset()))
			if _, err := dec.Token(); err != nil {
				cline, ccol := li.offsetToLineCol(closeStart)
				return nil, &snib.SiteError{File: file, Line: cline, Column: ccol, Message: fmt.Sprintf("unterminated JSON object: %v", err)}
			}
			return node, nil

		case '[':
			node := &dataNode{kind: nodeSequence, line: line, col: col}
			for dec.More() {
				elem, err := readJSONValue(file, raw, li, dec, int(dec.InputOffset()))
				if err != nil {
					return nil, err
				}
				node.elems = append(node.elems, elem)
			}
			// Consume closing ']'.
			closeStart := skipJSONSpace(raw, int(dec.InputOffset()))
			if _, err := dec.Token(); err != nil {
				cline, ccol := li.offsetToLineCol(closeStart)
				return nil, &snib.SiteError{File: file, Line: cline, Column: ccol, Message: fmt.Sprintf("unterminated JSON array: %v", err)}
			}
			return node, nil

		default:
			return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: fmt.Sprintf("unexpected JSON delimiter %q", v)}
		}

	case string:
		if err := checkJSONStringSurrogates(raw[start:end]); err != nil {
			return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: err.Error()}
		}
		return &dataNode{
			kind:     nodeScalar,
			line:     line,
			col:      col,
			value:    v,
			isString: true,
		}, nil

	case nil:
		return &dataNode{
			kind:   nodeScalar,
			line:   line,
			col:    col,
			isNull: true,
		}, nil

	case bool:
		return &dataNode{
			kind:  nodeScalar,
			line:  line,
			col:   col,
			value: strconv.FormatBool(v),
		}, nil

	case json.Number:
		return &dataNode{
			kind:  nodeScalar,
			line:  line,
			col:   col,
			value: v.String(),
		}, nil

	default:
		return nil, &snib.SiteError{File: file, Line: line, Column: col, Message: fmt.Sprintf("unexpected JSON token %T", tok)}
	}
}

// checkJSONStringSurrogates inspects a raw JSON string token (including quotes)
// and rejects any unpaired UTF-16 surrogate escape (\uD800..\uDFFF).
func checkJSONStringSurrogates(raw []byte) error {
	if len(raw) < 2 || raw[0] != '"' {
		return nil
	}
	inner := raw[1 : len(raw)-1]
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\\' {
			continue
		}
		i++
		if i >= len(inner) {
			break
		}
		if inner[i] != 'u' {
			continue
		}
		if i+4 >= len(inner) {
			return fmt.Errorf("incomplete unicode escape")
		}
		code, err := strconv.ParseUint(string(inner[i+1:i+5]), 16, 16)
		if err != nil {
			return fmt.Errorf("invalid unicode escape")
		}
		i += 4
		if code >= 0xD800 && code <= 0xDBFF {
			// Must be immediately followed by \uXXXX in 0xDC00..0xDFFF.
			if i+6 >= len(inner) || inner[i+1] != '\\' || inner[i+2] != 'u' {
				return fmt.Errorf("unpaired high surrogate escape \\u%04X", code)
			}
			low, err := strconv.ParseUint(string(inner[i+3:i+7]), 16, 16)
			if err != nil || low < 0xDC00 || low > 0xDFFF {
				return fmt.Errorf("unpaired high surrogate escape \\u%04X", code)
			}
			i += 6
		} else if code >= 0xDC00 && code <= 0xDFFF {
			return fmt.Errorf("unpaired low surrogate escape \\u%04X", code)
		}
	}
	return nil
}
