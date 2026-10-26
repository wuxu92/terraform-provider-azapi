package plugins

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
)

// Condition is a predicate on an ARM document, built with Equal,
// EqualWithDefault, OneOf, HasPrefix, Present, And, Or and Not. A condition is
// not known when it cannot be decided yet, typically because a value it reads
// is Unknown or absent; rules built on it are then skipped.
type Condition struct {
	// paths lists the paths the condition reads, for NewRegistry and the
	// resolve gate.
	paths []string
	eval  func(doc map[string]any) (holds, known bool)
}

// Eval reports whether c holds for doc, and whether that is known yet.
func (c Condition) Eval(doc map[string]any) (holds, known bool) {
	return c.eval(doc)
}

// valueCondition builds a Condition on the value at rawPath, which fn receives
// as nil when absent or null. A malformed path is never known; NewRegistry
// rejects it.
func valueCondition(rawPath string, fn func(v any) (holds, known bool)) Condition {
	p, err := parsePath(rawPath)
	valid := err == nil && !p.hasEach()
	return Condition{paths: []string{rawPath}, eval: func(doc map[string]any) (bool, bool) {
		if !valid {
			return false, false
		}
		v, _ := p.lookup(doc)
		return fn(v)
	}}
}

// Equal holds when the value at path equals value; strings compare ignoring
// case, and Go integers equal the JSON number of the same value. An absent,
// null or Unknown value is not known.
func Equal(path string, value any) Condition {
	want := jsonValue(value)
	return valueCondition(path, func(v any) (bool, bool) {
		if v == nil || IsUnknown(v) {
			return false, false
		}
		return equalValue(v, want), true
	})
}

// EqualWithDefault is Equal, except that an absent or null value is compared
// as defaultValue, the value Azure assumes when the property is omitted. Only
// an Unknown value is not known.
func EqualWithDefault(path string, value, defaultValue any) Condition {
	want, fallback := jsonValue(value), jsonValue(defaultValue)
	return valueCondition(path, func(v any) (bool, bool) {
		if IsUnknown(v) {
			return false, false
		}
		if v == nil {
			v = fallback
		}
		return equalValue(v, want), true
	})
}

// OneOf holds when the string at path equals one of values, ignoring case. An
// absent, null or Unknown value is not known.
func OneOf(path string, values ...string) Condition {
	return valueCondition(path, func(v any) (bool, bool) {
		s, ok := v.(string)
		if !ok {
			return false, false
		}
		return equalFoldAny(s, values...), true
	})
}

// HasPrefix holds when the string at path starts with prefix, ignoring case,
// e.g. HasPrefix("sku.name", "Premium_"). An absent, null or Unknown value is
// not known.
func HasPrefix(path, prefix string) Condition {
	return valueCondition(path, func(v any) (bool, bool) {
		s, ok := v.(string)
		if !ok {
			return false, false
		}
		return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix), true
	})
}

// Present holds when path has a non-null value. It is not known only when the
// value is Unknown.
func Present(path string) Condition {
	return valueCondition(path, func(v any) (bool, bool) {
		if IsUnknown(v) {
			return false, false
		}
		return v != nil, true
	})
}

// And holds when every condition holds. It is not known when any condition is
// not known.
func And(conditions ...Condition) Condition {
	return Condition{paths: conditionPaths(conditions), eval: func(doc map[string]any) (bool, bool) {
		all := true
		for _, c := range conditions {
			holds, known := c.Eval(doc)
			if !known {
				return false, false
			}
			all = all && holds
		}
		return all, true
	}}
}

// Or holds when any condition holds. It is not known when any condition is not
// known.
func Or(conditions ...Condition) Condition {
	return Condition{paths: conditionPaths(conditions), eval: func(doc map[string]any) (bool, bool) {
		anyHolds := false
		for _, c := range conditions {
			holds, known := c.Eval(doc)
			if !known {
				return false, false
			}
			anyHolds = anyHolds || holds
		}
		return anyHolds, true
	}}
}

// Not negates c.
func Not(c Condition) Condition {
	return Condition{paths: c.paths, eval: func(doc map[string]any) (bool, bool) {
		holds, known := c.Eval(doc)
		return !holds, known
	}}
}

func conditionPaths(conditions []Condition) []string {
	var out []string
	for _, c := range conditions {
		out = append(out, c.paths...)
	}
	return out
}

// Requirement reports a finding at Path when When holds but Then does not. It
// is skipped when either condition is not known.
type Requirement struct {
	Path string
	When Condition
	Then Condition
	// Message reads as a predicate on the value at Path. {<path>} placeholders,
	// e.g. {kind}, are replaced by the value at that path in the document.
	Message string
}

var placeholder = regexp.MustCompile(`\{([A-Za-z0-9_.]+)\}`)

// paths returns every path r reads: Path, the paths of When and Then, and the
// message placeholders.
func (r Requirement) paths() []string {
	out := append([]string{r.Path}, r.When.paths...)
	out = append(out, r.Then.paths...)
	for _, m := range placeholder.FindAllStringSubmatch(r.Message, -1) {
		out = append(out, m[1])
	}
	return out
}

func (r Requirement) validate() error {
	if r.When.eval == nil || r.Then.eval == nil {
		return fmt.Errorf("When and Then must both be set")
	}
	if r.Message == "" {
		return fmt.Errorf("message is empty")
	}
	for _, raw := range r.paths() {
		parsed, err := parsePath(raw)
		if err != nil {
			return err
		}
		if parsed.hasEach() {
			return fmt.Errorf("path %q must not contain []", raw)
		}
	}
	return nil
}

// checkRequirements evaluates requirements against doc, in order.
func checkRequirements(doc map[string]any, requirements []Requirement) []Finding {
	var out []Finding
	for _, r := range requirements {
		when, known := r.When.Eval(doc)
		if !known || !when {
			continue
		}
		then, known := r.Then.Eval(doc)
		if !known || then {
			continue
		}
		out = append(out, Finding{Path: r.Path, Message: expandPaths(r.Message, doc)})
	}
	return out
}

// expandPaths replaces {<path>} in message with the value at path in doc.
func expandPaths(message string, doc map[string]any) string {
	return placeholder.ReplaceAllStringFunc(message, func(m string) string {
		v, _ := Value(doc, m[1:len(m)-1])
		if v == nil || IsUnknown(v) {
			return m
		}
		return fmt.Sprint(v)
	})
}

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

func equalValue(v, want any) bool {
	if w, ok := want.(string); ok {
		s, ok := v.(string)
		return ok && strings.EqualFold(s, w)
	}
	return reflect.DeepEqual(v, want)
}

func equalFoldAny(s string, values ...string) bool {
	for _, v := range values {
		if strings.EqualFold(s, v) {
			return true
		}
	}
	return false
}
