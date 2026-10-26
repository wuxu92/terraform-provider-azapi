package plugins

import (
	"fmt"
)

// Helpers for CustomizeDiff and BeforePut functions that read ARM documents and
// report findings. Paths use the Value syntax: no [] wildcard.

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
