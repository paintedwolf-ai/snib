package data

import (
	"fmt"
	"strings"
)

type segKind int

const (
	segField segKind = iota
	segWildcard
	segSeqOnly
)

type pathSeg struct {
	kind      segKind
	name      string
	optional  bool
	expandSeq bool
}

func isPathNameChar(c byte) bool {
	return (c >= 'A' && c <= 'Z') ||
		(c >= 'a' && c <= 'z') ||
		(c >= '0' && c <= '9') ||
		c == '_' || c == '-'
}

func isValidPathName(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isPathNameChar(s[i]) {
			return false
		}
	}
	return true
}

func parseSegment(raw string, strictName bool) (pathSeg, error) {
	if raw == "" {
		return pathSeg{}, fmt.Errorf("empty path segment")
	}
	s := raw
	expandSeq := false
	if strings.HasSuffix(s, "[*]") {
		expandSeq = true
		s = strings.TrimSuffix(s, "[*]")
	}
	if s == "" {
		if expandSeq {
			return pathSeg{kind: segSeqOnly, expandSeq: true}, nil
		}
		return pathSeg{}, fmt.Errorf("empty path segment")
	}
	if s == "*" {
		return pathSeg{kind: segWildcard, expandSeq: expandSeq}, nil
	}
	optional := false
	if strings.HasSuffix(s, "?") {
		optional = true
		s = strings.TrimSuffix(s, "?")
	}
	if s == "" {
		return pathSeg{}, fmt.Errorf("invalid path segment %q", raw)
	}
	if strictName && !isValidPathName(s) {
		return pathSeg{}, fmt.Errorf("invalid path segment %q: use ValuesAt/KeysAt for keys outside [A-Za-z0-9_-]", raw)
	}
	return pathSeg{
		kind:      segField,
		name:      s,
		optional:  optional,
		expandSeq: expandSeq,
	}, nil
}

func parsePathString(p string) ([]pathSeg, error) {
	if p == "" {
		return nil, fmt.Errorf("data path must not be empty")
	}
	parts := strings.Split(p, ".")
	out := make([]pathSeg, 0, len(parts))
	for _, part := range parts {
		seg, err := parseSegment(part, true)
		if err != nil {
			return nil, fmt.Errorf("invalid data path %q: %w", p, err)
		}
		out = append(out, seg)
	}
	return out, nil
}

func parsePathSegments(segments []string) ([]pathSeg, error) {
	if len(segments) == 0 {
		return nil, fmt.Errorf("data path must contain at least one segment")
	}
	out := make([]pathSeg, 0, len(segments))
	for _, raw := range segments {
		seg, err := parseSegment(raw, false)
		if err != nil {
			return nil, fmt.Errorf("invalid data path segment %q: %w", raw, err)
		}
		out = append(out, seg)
	}
	return out, nil
}
