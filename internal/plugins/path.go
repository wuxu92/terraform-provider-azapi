package plugins

import (
	"fmt"
	"strconv"
	"strings"
)

// An ARM JSON path is a dot-separated list of property names within the ARM
// request document: the request body plus the resource "name" and "location".
// A "[]" suffix on a segment steps into every element of the array at that
// property, e.g. "properties.accessPolicies[].permissions.keys[]".
type path []segment

type segment struct {
	key  string
	each bool
}

func parsePath(raw string) (path, error) {
	if raw == "" {
		return nil, fmt.Errorf("path is empty")
	}
	parts := strings.Split(raw, ".")
	out := make(path, 0, len(parts))
	for _, part := range parts {
		key, each := strings.CutSuffix(part, "[]")
		if key == "" || strings.ContainsAny(key, "[]") {
			return nil, fmt.Errorf("path %q: invalid segment %q", raw, part)
		}
		out = append(out, segment{key: key, each: each})
	}
	return out, nil
}

func (p path) hasEach() bool {
	for _, seg := range p {
		if seg.each {
			return true
		}
	}
	return false
}

// parseFlatPath parses a path without array markers.
func parseFlatPath(raw string) (path, error) {
	p, err := parsePath(raw)
	if err == nil && p.hasEach() {
		err = fmt.Errorf("path %q must not contain []", raw)
	}
	return p, err
}

// visit calls fn with the concrete location and value of every value p
// addresses in doc. Nothing below an unknown value is visited: it cannot be
// checked before apply.
func (p path) visit(doc any, fn func(at string, v any)) {
	p.walk(doc, "", fn)
}

func (p path) walk(v any, at string, fn func(string, any)) {
	if len(p) == 0 {
		fn(at, v)
		return
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return
	}
	seg := p[0]
	child, ok := obj[seg.key]
	if !ok {
		return
	}
	if at != "" {
		at += "."
	}
	at += seg.key
	if !seg.each {
		p[1:].walk(child, at, fn)
		return
	}
	items, ok := child.([]any)
	if !ok {
		return
	}
	for i, item := range items {
		p[1:].walk(item, at+"["+strconv.Itoa(i)+"]", fn)
	}
}

// lookup returns the value at a path without array markers and whether every
// segment is present. A path through an unknown value yields Unknown.
func (p path) lookup(doc any) (any, bool) {
	v := doc
	for _, seg := range p {
		if IsUnknown(v) {
			return Unknown, true
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = obj[seg.key]; !ok {
			return nil, false
		}
	}
	return v, true
}

// Value returns the value at a dot-separated path without array markers, and
// whether every segment is present. A path through an unknown value yields
// Unknown. It is meant for CustomizeDiff and BeforePut implementations.
func Value(doc map[string]any, rawPath string) (any, bool) {
	p, err := parseFlatPath(rawPath)
	if err != nil {
		return nil, false
	}
	return p.lookup(doc)
}
