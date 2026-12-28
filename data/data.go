// Package data extracts located string keys and values from YAML and JSON
// files for snib invariants.
package data

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/paintedwolf-ai/snib"
)

type nodeKind int

const (
	nodeMapping nodeKind = iota
	nodeSequence
	nodeScalar
)

type mapEntry struct {
	key *dataNode
	val *dataNode
}

type dataNode struct {
	kind        nodeKind
	line        int
	col         int
	value       string
	isString    bool
	isNull      bool
	plainScalar bool
	entries     []mapEntry
	elems       []*dataNode
}

func (n *dataNode) lookup(name string) (*dataNode, bool) {
	for _, e := range n.entries {
		if e.key.value == name {
			return e.val, true
		}
	}
	return nil, false
}

// Values selects string scalar values from file at the dot-separated path.
// Dot-paths support field names in [A-Za-z0-9_-] along with '.', '?', '*', and
// '[*]' path operators. Use ValuesAt to traverse literal mapping keys that
// contain dots, operator characters, or other characters outside [A-Za-z0-9_-].
func Values(r *snib.Run, file string, path string) []snib.Item {
	segs, err := parsePathString(path)
	if err != nil {
		r.Fatal(&snib.SiteError{File: cleanDataPath(file), Message: err.Error()})
	}
	return queryData(r, file, segs, false)
}

// ValuesAt selects string scalar values from file using explicit literal
// mapping-key segments. Every segment is matched verbatim as a required mapping
// key with no operator parsing ('?', '*', '[*]', '.', and '$defs' are all
// treated as literal key names).
func ValuesAt(r *snib.Run, file string, segments ...string) []snib.Item {
	segs, err := parsePathSegments(segments)
	if err != nil {
		r.Fatal(&snib.SiteError{File: cleanDataPath(file), Message: err.Error()})
	}
	return queryData(r, file, segs, false)
}

// Keys selects mapping keys from file at the dot-separated path.
// Dot-paths support field names in [A-Za-z0-9_-] along with '.', '?', '*', and
// '[*]' path operators. Use KeysAt to traverse literal mapping keys that
// contain dots, operator characters, or other characters outside [A-Za-z0-9_-].
func Keys(r *snib.Run, file string, path string) []snib.Item {
	segs, err := parsePathString(path)
	if err != nil {
		r.Fatal(&snib.SiteError{File: cleanDataPath(file), Message: err.Error()})
	}
	return queryData(r, file, segs, true)
}

// KeysAt selects mapping keys from file using explicit literal mapping-key
// segments. Every segment is matched verbatim as a required mapping key with no
// operator parsing ('?', '*', '[*]', '.', and '$defs' are all treated as
// literal key names).
func KeysAt(r *snib.Run, file string, segments ...string) []snib.Item {
	segs, err := parsePathSegments(segments)
	if err != nil {
		r.Fatal(&snib.SiteError{File: cleanDataPath(file), Message: err.Error()})
	}
	return queryData(r, file, segs, true)
}

func cleanDataPath(file string) string {
	if !fs.ValidPath(file) || file == "." || strings.Contains(file, `\`) || !filepath.IsLocal(file) {
		return ""
	}
	return file
}

type parsedDocument struct {
	root       *dataNode
	isYAML     bool
	missing    bool
	missingMsg string
	err        error
}

// loadDocument reads, validates, and parses file at most once per Corpus,
// caching both parsed documents and failures so repeated queries across paths
// and rules always observe a single consistent snapshot.
func loadDocument(c *snib.Corpus, file string) parsedDocument {
	return snib.Part(c, "snib/data:"+file, func() (parsedDocument, error) {
		ext := strings.ToLower(filepath.Ext(file))
		isYAML := ext == ".yaml" || ext == ".yml"
		isJSON := ext == ".json"
		if !isYAML && !isJSON {
			return parsedDocument{
				err: &snib.SiteError{
					File:    file,
					Message: fmt.Sprintf("unsupported data file extension %q (expected .yaml, .yml, or .json)", ext),
				},
			}, nil
		}

		raw, err := c.ReadFile(file)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return parsedDocument{
					missing:    true,
					missingMsg: fmt.Sprintf("file %s does not exist", file),
				}, nil
			}
			return parsedDocument{
				err: &snib.SiteError{File: file, Message: fmt.Sprintf("read %s: %v", file, err)},
			}, nil
		}
		if len(raw) == 0 {
			if isYAML {
				return parsedDocument{err: &snib.SiteError{File: file, Message: "empty YAML document"}}, nil
			}
			return parsedDocument{err: &snib.SiteError{File: file, Message: "empty JSON document"}}, nil
		}

		if line, col, err := validateUTF8(raw); err != nil {
			return parsedDocument{
				err: &snib.SiteError{File: file, Line: line, Column: col, Message: err.Error()},
			}, nil
		}

		li := newLineIndex(raw)
		var root *dataNode
		if isYAML {
			root, err = parseYAML(file, raw, li)
		} else {
			root, err = parseJSON(file, raw, li)
		}
		if err != nil {
			return parsedDocument{err: err}, nil
		}
		return parsedDocument{root: root, isYAML: isYAML}, nil
	})
}

func queryData(r *snib.Run, file string, segs []pathSeg, wantKeys bool) []snib.Item {
	if !fs.ValidPath(file) || file == "." || strings.Contains(file, `\`) || !filepath.IsLocal(file) {
		r.Fatalf("invalid corpus-relative file path %q", file)
	}

	doc := loadDocument(r.Corpus, file)
	if doc.missing {
		r.ReportMissingAnchor(snib.InputSite{File: file}, "%s", doc.missingMsg)
		return nil
	}
	if doc.err != nil {
		r.Fatal(doc.err)
	}

	nodes := []*dataNode{doc.root}
	for _, seg := range segs {
		var next []*dataNode
		switch seg.kind {
		case segSeqOnly:
			next = nodes

		case segField:
			if !seg.optional {
				for _, n := range nodes {
					if n.kind != nodeMapping {
						r.Fatal(&snib.SiteError{
							File:    file,
							Line:    n.line,
							Column:  n.col,
							Message: fmt.Sprintf("field %q requires a mapping", seg.name),
						})
					}
					child, ok := n.lookup(seg.name)
					if !ok {
						r.ReportMissingAnchor(
							snib.InputSite{File: file, Line: n.line, Column: n.col},
							"required field %q not found", seg.name,
						)
						return nil
					}
					next = append(next, child)
				}
			} else {
				matched := 0
				for _, n := range nodes {
					if n.kind != nodeMapping {
						r.Fatal(&snib.SiteError{
							File:    file,
							Line:    n.line,
							Column:  n.col,
							Message: fmt.Sprintf("optional field %q requires a mapping", seg.name),
						})
					}
					child, ok := n.lookup(seg.name)
					if !ok {
						continue
					}
					if child.kind == nodeScalar && child.isNull {
						r.Fatal(&snib.SiteError{
							File:    file,
							Line:    child.line,
							Column:  child.col,
							Message: fmt.Sprintf("optional field %q is null", seg.name),
						})
					}
					matched++
					next = append(next, child)
				}
				if len(nodes) > 0 && matched == 0 {
					r.Fatal(&snib.SiteError{
						File:    file,
						Message: fmt.Sprintf("optional field %q absent in every branch", seg.name),
					})
				}
			}

		case segWildcard:
			for _, n := range nodes {
				if n.kind != nodeMapping {
					r.Fatal(&snib.SiteError{
						File:    file,
						Line:    n.line,
						Column:  n.col,
						Message: "wildcard '*' requires a mapping",
					})
				}
				for _, e := range n.entries {
					next = append(next, e.val)
				}
			}
		}

		if seg.expandSeq {
			var expanded []*dataNode
			for _, n := range next {
				if n.kind != nodeSequence {
					r.Fatal(&snib.SiteError{
						File:    file,
						Line:    n.line,
						Column:  n.col,
						Message: "sequence selector '[*]' requires a sequence",
					})
				}
				expanded = append(expanded, n.elems...)
			}
			nodes = expanded
		} else {
			nodes = next
		}
	}

	items := make([]snib.Item, 0, len(nodes))
	if wantKeys {
		for _, n := range nodes {
			if n.kind != nodeMapping {
				r.Fatal(&snib.SiteError{
					File:    file,
					Line:    n.line,
					Column:  n.col,
					Message: "Keys requires a mapping",
				})
			}
			for _, e := range n.entries {
				if err := checkStringScalar(file, e.key, doc.isYAML); err != nil {
					r.Fatal(err)
				}
				items = append(items, snib.InputItem(snib.InputSite{
					File:   file,
					Line:   e.key.line,
					Column: e.key.col,
					Key:    e.key.value,
				}))
			}
		}
	} else {
		for _, n := range nodes {
			if err := checkStringScalar(file, n, doc.isYAML); err != nil {
				r.Fatal(err)
			}
			items = append(items, snib.InputItem(snib.InputSite{
				File:   file,
				Line:   n.line,
				Column: n.col,
				Key:    n.value,
			}))
		}
	}
	return items
}

func checkStringScalar(file string, n *dataNode, isYAML bool) error {
	if n.kind != nodeScalar {
		return &snib.SiteError{
			File:    file,
			Line:    n.line,
			Column:  n.col,
			Message: "expected a string scalar",
		}
	}
	if n.isString {
		return nil
	}
	if isYAML {
		if n.plainScalar {
			return &snib.SiteError{
				File:    file,
				Line:    n.line,
				Column:  n.col,
				Message: fmt.Sprintf("plain scalar %q is not an unambiguous string; quote it", n.value),
			}
		}
		return &snib.SiteError{
			File:    file,
			Line:    n.line,
			Column:  n.col,
			Message: "scalar is not a quoted or valid plain string; quote it",
		}
	}
	return &snib.SiteError{
		File:    file,
		Line:    n.line,
		Column:  n.col,
		Message: "expected a JSON string",
	}
}
