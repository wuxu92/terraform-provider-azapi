package plugins

import (
	"fmt"
	"reflect"
	"strings"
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
func Set(doc map[string]any, rawPath string, v any) {
	if p, err := parseFlatPath(rawPath); err == nil {
		p.set(doc, v)
	}
}

// SetIfAbsent is Set for a value that is absent or null.
func SetIfAbsent(doc map[string]any, rawPath string, v any) {
	if p, err := parseFlatPath(rawPath); err == nil {
		p.setIfAbsent(doc, v)
	}
}

// Delete removes the value at path.
func Delete(doc map[string]any, rawPath string) {
	if p, err := parseFlatPath(rawPath); err == nil {
		p.delete(doc)
	}
}

// WithoutIgnoredPaths returns a copy of planned with the value at each
// ignore_body_changes path replaced by the value in prior, or removed when
// prior has none, as azapi_resource plans it: ignored properties never
// decide a plan-time outcome, whether or not the rest of the body is known.
func WithoutIgnoredPaths(planned, prior map[string]any, ignored []string) map[string]any {
	out, _ := Copy(planned).(map[string]any)
	for _, raw := range ignored {
		if v, _ := Value(prior, raw); v != nil {
			Set(out, raw, Copy(v))
		} else {
			Delete(out, raw)
		}
	}
	return out
}

// Copy returns a deep copy of a document value: its objects and arrays are
// copied, other values are shared.
func Copy(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = Copy(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = Copy(e)
		}
		return out
	}
	return v
}

func (p path) set(doc map[string]any, v any) {
	if obj, key, ok := p.parent(doc, true); ok {
		obj[key] = v
	}
}

func (p path) setIfAbsent(doc map[string]any, v any) {
	if obj, key, ok := p.parent(doc, true); ok && obj[key] == nil {
		obj[key] = v
	}
}

func (p path) delete(doc map[string]any) {
	if obj, key, ok := p.parent(doc, false); ok {
		delete(obj, key)
	}
}

// parent returns the object holding the last segment of p, a path without
// array markers, in doc, and that segment's key. With create, missing or null
// objects on the way are created.
func (p path) parent(doc map[string]any, create bool) (map[string]any, string, bool) {
	if len(p) == 0 || doc == nil {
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

// Value shapes: rules compare and print values in their encoding/json shapes.

// jsonValue converts Go integers to float64, the type encoding/json decodes
// numbers to.
func jsonValue(v any) any {
	switch n := v.(type) {
	case int:
		return float64(n)
	case int32:
		return float64(n)
	case int64:
		return float64(n)
	}
	return v
}

// jsonValues is jsonValue for each of values.
func jsonValues(values []any) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = jsonValue(v)
	}
	return out
}

// equalValue reports whether v equals want: strings ignoring case, other
// values exactly.
func equalValue(v, want any) bool {
	if w, ok := want.(string); ok {
		s, ok := v.(string)
		return ok && strings.EqualFold(s, w)
	}
	return reflect.DeepEqual(v, want)
}

// equalAny reports whether v equals one of values, as equalValue compares.
func equalAny(v any, values []any) bool {
	for _, want := range values {
		if equalValue(v, want) {
			return true
		}
	}
	return false
}

func equalFoldAny(s string, values ...string) bool {
	for _, v := range values {
		if strings.EqualFold(s, v) {
			return true
		}
	}
	return false
}

// display formats a value for a message: strings unquoted, scalars as JSON
// would print them, composites by kind.
func display(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case []any, map[string]any:
		return describe(v)
	}
	return fmt.Sprint(v)
}

// describe formats a value for a check error: strings quoted, scalars as JSON
// would print them, composites by kind.
func describe(v any) string {
	switch v := v.(type) {
	case string:
		return fmt.Sprintf("%q", v)
	case float64, bool:
		return fmt.Sprintf("%v", v)
	case []any:
		return "a list"
	case map[string]any:
		return "an object"
	default:
		return fmt.Sprintf("%T", v)
	}
}
