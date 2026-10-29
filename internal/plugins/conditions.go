package plugins

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
)

// Condition is a predicate on an ARM document. A condition is not known when it
// cannot be decided yet, typically because a value it reads is Unknown, or
// absent with nothing to fall back to; rules built on it are then skipped. The
// zero Condition always holds.
//
// Conditions on a value (Equal, OneOf, HasPrefix, Compare, ComparePaths,
// EqualPaths) read an absent value from its fallback: the remote value, else
// the prior value, else Rules.Defaults. Conditions on presence (Present,
// Absent, Empty) read the document only.
type Condition struct {
	// paths lists the paths the condition reads, for NewRegistry and the
	// resolve gate.
	paths []string
	eval  func(s scope) (holds, known bool)
}

// Eval reports whether c holds for doc, and whether that is known yet.
func (c Condition) Eval(doc map[string]any) (holds, known bool) {
	return c.holds(scope{doc: doc})
}

func (c Condition) holds(s scope) (bool, bool) {
	if c.eval == nil {
		return true, true
	}
	return c.eval(s)
}

// scope is what conditions and message placeholders read: the document, the
// array element a ForEach requirement is visiting, and the fallback for an
// absent value.
type scope struct {
	doc      map[string]any
	elem     any
	fallback func(raw string) any
}

// ref is a path a condition reads. A path starting with "." is relative to the
// array element a ForEach requirement is visiting.
type ref struct {
	raw      string
	path     path
	relative bool
	err      error
}

func newRef(raw string) ref {
	relative := strings.HasPrefix(raw, ".")
	p, err := parseFlatPath(strings.TrimPrefix(raw, "."))
	return ref{raw: raw, path: p, relative: relative, err: err}
}

// get returns the value at r, or nil when it is absent.
func (r ref) get(s scope) any {
	if r.err != nil {
		return nil
	}
	root := any(s.doc)
	if r.relative {
		root = s.elem
	}
	v, _ := r.path.lookup(root)
	return v
}

// value is get, falling back for an absent or null value.
func (r ref) value(s scope) any {
	v := r.get(s)
	if v == nil && !r.relative && s.fallback != nil {
		v = s.fallback(r.raw)
	}
	return v
}

// checkRefs reports a malformed path among raws, or a relative path when
// relative paths are not allowed.
func checkRefs(raws []string, relativeOK bool) error {
	for _, raw := range raws {
		r := newRef(raw)
		if r.err != nil {
			return r.err
		}
		if r.relative && !relativeOK {
			return fmt.Errorf("path %q is relative outside ForEach", raw)
		}
	}
	return nil
}

// valueCondition builds a Condition on the value at raw, which fn receives as
// nil when absent or null. With fallback, an absent value is read from the
// scope's fallback.
func valueCondition(raw string, fallback bool, fn func(v any) (holds, known bool)) Condition {
	r := newRef(raw)
	return Condition{paths: []string{raw}, eval: func(s scope) (bool, bool) {
		if fallback {
			return fn(r.value(s))
		}
		return fn(r.get(s))
	}}
}

// onValue adapts a predicate on a present, known value; an absent or Unknown
// value is not known.
func onValue(fn func(v any) bool) func(any) (bool, bool) {
	return func(v any) (bool, bool) {
		if v == nil || IsUnknown(v) {
			return false, false
		}
		return fn(v), true
	}
}

// Equal holds when the value at path equals value; strings compare ignoring
// case, and Go integers equal the JSON number of the same value.
func Equal(path string, value any) Condition {
	want := jsonValue(value)
	return valueCondition(path, true, onValue(func(v any) bool { return equalValue(v, want) }))
}

// OneOf holds when the string at path equals one of values, ignoring case.
func OneOf(path string, values ...string) Condition {
	return valueCondition(path, true, onValue(func(v any) bool {
		s, ok := v.(string)
		return ok && equalFoldAny(s, values...)
	}))
}

// HasPrefix holds when the string at path starts with prefix, ignoring case,
// e.g. HasPrefix("sku.name", "Premium_").
func HasPrefix(path, prefix string) Condition {
	return valueCondition(path, true, onValue(func(v any) bool {
		s, ok := v.(string)
		return ok && len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
	}))
}

// Op compares two numbers.
type Op func(a, b float64) bool

// Comparison operators for Compare and ComparePaths.
var (
	LessThan    Op = func(a, b float64) bool { return a < b }
	AtMost      Op = func(a, b float64) bool { return a <= b }
	GreaterThan Op = func(a, b float64) bool { return a > b }
	AtLeast     Op = func(a, b float64) bool { return a >= b }
)

// Compare holds when the number at path compares to value with op, e.g.
// Compare("properties.days", AtMost, 365).
func Compare(path string, op Op, value float64) Condition {
	return valueCondition(path, true, onValue(func(v any) bool {
		f, ok := v.(float64)
		return ok && op(f, value)
	}))
}

// ComparePaths holds when the number at a compares to the number at b with op.
func ComparePaths(a string, op Op, b string) Condition {
	return pathsCondition(a, b, func(x, y any) bool {
		fx, okx := x.(float64)
		fy, oky := y.(float64)
		return okx && oky && op(fx, fy)
	})
}

// EqualPaths holds when the values at a and b are equal; strings compare
// ignoring case.
func EqualPaths(a, b string) Condition {
	return pathsCondition(a, b, equalValue)
}

// pathsCondition builds a Condition on the values at a and b; it is not known
// when either is absent or Unknown.
func pathsCondition(a, b string, fn func(x, y any) bool) Condition {
	ra, rb := newRef(a), newRef(b)
	return Condition{paths: []string{a, b}, eval: func(s scope) (bool, bool) {
		x, y := ra.value(s), rb.value(s)
		if x == nil || y == nil || IsUnknown(x) || IsUnknown(y) {
			return false, false
		}
		return fn(x, y), true
	}}
}

// Present holds when path has a non-null value. It is not known only when the
// value is Unknown.
func Present(path string) Condition {
	return valueCondition(path, false, func(v any) (bool, bool) {
		if IsUnknown(v) {
			return false, false
		}
		return v != nil, true
	})
}

// Absent holds when path is absent or null. It is not known only when the value
// is Unknown.
func Absent(path string) Condition {
	return Not(Present(path))
}

// Empty holds when path is absent, null, or an empty array or object. It is not
// known only when the value is Unknown.
func Empty(path string) Condition {
	return valueCondition(path, false, func(v any) (bool, bool) {
		switch v := v.(type) {
		case nil:
			return true, true
		case []any:
			return len(v) == 0, true
		case map[string]any:
			return len(v) == 0, true
		}
		return false, !IsUnknown(v)
	})
}

// And holds when every condition holds. It is not known when any condition is
// not known.
func And(conditions ...Condition) Condition {
	return Condition{paths: conditionPaths(conditions), eval: func(s scope) (bool, bool) {
		all := true
		for _, c := range conditions {
			holds, known := c.holds(s)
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
	return Condition{paths: conditionPaths(conditions), eval: func(s scope) (bool, bool) {
		anyHolds := false
		for _, c := range conditions {
			holds, known := c.holds(s)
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
	return Condition{paths: c.paths, eval: func(s scope) (bool, bool) {
		holds, known := c.holds(s)
		return known && !holds, known
	}}
}

// countPresent holds when fn holds for the number of paths with a non-null
// value. It is not known when any value is Unknown.
func countPresent(paths []string, fn func(n int) bool) Condition {
	present := make([]Condition, len(paths))
	for i, p := range paths {
		present[i] = Present(p)
	}
	return Condition{paths: paths, eval: func(s scope) (bool, bool) {
		n := 0
		for _, c := range present {
			holds, known := c.holds(s)
			if !known {
				return false, false
			}
			if holds {
				n++
			}
		}
		return fn(n), true
	}}
}

func conditionPaths(conditions []Condition) []string {
	var out []string
	for _, c := range conditions {
		out = append(out, c.paths...)
	}
	return out
}

// Phase restricts when a Requirement runs.
type Phase int

const (
	// Always runs on create and update.
	Always Phase = iota
	// Create runs only when the resource is being created.
	Create
	// Update runs only when an existing resource is being updated.
	Update
)

func (p Phase) applies(creating bool) bool {
	return p == Always || (p == Create) == creating
}

// Requirement reports a finding at Path when When holds but Then does not. It
// is skipped when either condition is not known. An empty When always holds.
type Requirement struct {
	Path string
	When Condition
	Then Condition
	// Message reads as a predicate on the value at Path. {<path>} placeholders,
	// e.g. {kind}, are replaced by the value at that path.
	Message string
	// On restricts the requirement to create or update.
	On Phase
	// Severity Warning reports the finding as a warning even when the plugin
	// is enforced.
	Severity Severity

	// each is the array path set by ForEach.
	each string
}

// ForEach evaluates r against every element of the array at arrayPath. Paths
// in r starting with "." are relative to the element, e.g. ".tenantId", and a
// relative Path makes findings carry the element index, e.g.
// "properties.accessPolicies[2].tenantId". ForEach does not nest.
func ForEach(arrayPath string, r Requirement) Requirement {
	r.each = arrayPath
	return r
}

// RequiredWhen returns one requirement per path: when `when` holds, the path
// must be set. message reads as a predicate, e.g. "must be set when
// `properties.directoryServiceOptions` is AD".
func RequiredWhen(when Condition, message string, paths ...string) []Requirement {
	out := make([]Requirement, len(paths))
	for i, p := range paths {
		out[i] = Requirement{Path: p, When: when, Then: Present(p), Message: message}
	}
	return out
}

// ConflictsWith requires that none of others is set when path is.
func ConflictsWith(path string, others ...string) Requirement {
	absent := make([]Condition, len(others))
	for i, o := range others {
		absent[i] = Absent(o)
	}
	return Requirement{Path: path, When: Present(path), Then: And(absent...),
		Message: "cannot be set together with " + quotePaths(others)}
}

// ExactlyOneOf requires that exactly one of paths is set. Findings are at the
// first path.
func ExactlyOneOf(paths ...string) Requirement {
	return Requirement{Path: paths[0], Then: countPresent(paths, func(n int) bool { return n == 1 }),
		Message: fmt.Sprintf("is one of %s, of which exactly one must be set", quotePaths(paths))}
}

// AtLeastOneOf requires that at least one of paths is set. Findings are at the
// first path.
func AtLeastOneOf(paths ...string) Requirement {
	return Requirement{Path: paths[0], Then: countPresent(paths, func(n int) bool { return n >= 1 }),
		Message: fmt.Sprintf("is one of %s, of which at least one must be set", quotePaths(paths))}
}

func quotePaths(paths []string) string {
	return "`" + strings.Join(paths, "`, `") + "`"
}

var placeholder = regexp.MustCompile(`\{([A-Za-z0-9_.]+)\}`)

// paths returns every path r reads as written: Path, the paths of When and
// Then, and the message placeholders.
func (r Requirement) paths() []string {
	out := append([]string{r.Path}, r.When.paths...)
	out = append(out, r.Then.paths...)
	for _, m := range placeholder.FindAllStringSubmatch(r.Message, -1) {
		out = append(out, m[1])
	}
	return out
}

// gatePaths returns the paths of r with relative paths anchored at the ForEach
// array, e.g. "properties.accessPolicies[].tenantId", for the resolve gate.
func (r Requirement) gatePaths() []string {
	var out []string
	if r.each != "" {
		out = append(out, r.each)
	}
	for _, raw := range r.paths() {
		if strings.HasPrefix(raw, ".") {
			raw = r.each + "[]" + raw
		}
		out = append(out, raw)
	}
	return out
}

func (r Requirement) validate() error {
	if r.Then.eval == nil {
		return fmt.Errorf("the Then condition is not set")
	}
	if r.Message == "" {
		return fmt.Errorf("message is empty")
	}
	if r.each != "" {
		if _, err := parseFlatPath(r.each); err != nil {
			return fmt.Errorf("ForEach: %w", err)
		}
	}
	return checkRefs(r.paths(), r.each != "")
}

// checkRequirements evaluates the requirements that apply to d against the
// planned document, in order.
func checkRequirements(d Diff, requirements []Requirement, fallback func(string) any) []Finding {
	var out []Finding
	for _, r := range requirements {
		if !r.On.applies(d.Prior == nil) {
			continue
		}
		s := scope{doc: d.Planned, fallback: fallback}
		if r.each == "" {
			out = r.check(s, "", out)
			continue
		}
		items, _ := Value(d.Planned, r.each)
		list, _ := items.([]any)
		for i, item := range list {
			s.elem = item
			out = r.check(s, fmt.Sprintf("%s[%d]", r.each, i), out)
		}
	}
	return out
}

// check appends the finding of r in s, if any; at is the element path a
// relative Path is appended to.
func (r Requirement) check(s scope, at string, out []Finding) []Finding {
	if holds, known := r.When.holds(s); !known || !holds {
		return out
	}
	if holds, known := r.Then.holds(s); !known || holds {
		return out
	}
	path := r.Path
	if strings.HasPrefix(path, ".") {
		path = at + path
	}
	return append(out, Finding{Path: path, Message: expandPaths(r.Message, s), Severity: r.Severity})
}

// expandPaths replaces {<path>} in message with the value at path.
func expandPaths(message string, s scope) string {
	return placeholder.ReplaceAllStringFunc(message, func(m string) string {
		v := newRef(m[1 : len(m)-1]).value(s)
		if v == nil || IsUnknown(v) {
			return m
		}
		return display(v)
	})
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
