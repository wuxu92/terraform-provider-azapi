package plugins

import (
	"fmt"
)

// Helpers for CustomizeDiff and BeforePut functions that read and edit ARM
// documents and report findings. Paths use the Value syntax: no [] wildcard.

// String returns the string at path. ok is false when the value is absent,
// null, Unknown or not a string.
func String(doc map[string]any, path string) (s string, ok bool) {
	v, _ := Value(doc, path)
	s, ok = v.(string)
	return s, ok
}

// IsUnknownAt reports whether the value at path is Unknown.
func IsUnknownAt(doc map[string]any, path string) bool {
	v, _ := Value(doc, path)
	return IsUnknown(v)
}

// Findingf returns a Finding at path with a formatted message.
func Findingf(path, format string, args ...any) Finding {
	return Finding{Path: path, Message: fmt.Sprintf(format, args...)}
}

// Set sets the value at path, creating missing objects on the way. It does
// nothing when a value other than an object is in the way.
func Set(doc map[string]any, path string, v any) {
	if obj, key, ok := parent(doc, path, true); ok {
		obj[key] = v
	}
}

// SetIfAbsent is Set for a value that is absent or null.
func SetIfAbsent(doc map[string]any, path string, v any) {
	if obj, key, ok := parent(doc, path, true); ok && obj[key] == nil {
		obj[key] = v
	}
}

// Delete removes the value at path.
func Delete(doc map[string]any, path string) {
	if obj, key, ok := parent(doc, path, false); ok {
		delete(obj, key)
	}
}

// parent returns the object holding the last segment of raw in doc, and that
// segment's key. With create, missing or null objects on the way are created.
func parent(doc map[string]any, raw string, create bool) (map[string]any, string, bool) {
	p, err := parseFlatPath(raw)
	if err != nil || doc == nil {
		return nil, "", false
	}
	obj := doc
	for _, seg := range p[:len(p)-1] {
		next, ok := obj[seg.key].(map[string]any)
		if !ok {
			if !create || obj[seg.key] != nil {
				return nil, "", false
			}
			next = map[string]any{}
			obj[seg.key] = next
		}
		obj = next
	}
	return obj, p[len(p)-1].key, true
}
