package plugins

import (
	"fmt"
	"regexp"
	"strings"
)

// Condition is a predicate on an ARM document, kept as data so it can be
// inspected (Paths, String) as well as evaluated. A condition is not known
// when it cannot be decided yet: a value it reads is Unknown or Hidden, or the
// value is absent and nothing tells whether Azure has one. Rules built on a
// condition that is not known are skipped. The zero Condition always holds.
//
// Conditions on a value (Equal, OneOf, HasPrefix, Compare, ComparePaths,
// EqualPaths) read the effective value: the planned value, else for a
// property the plan omits, the value Azure has (see Diff). Planned restricts
// them to the planned document. Conditions on presence (Present, Absent,
// Empty) read the planned document only.
type Condition struct {
	op       condOp
	path     string
	path2    string
	values   []any
	cmp      Op
	number   float64
	children []Condition
	// planned restricts value reads to the planned document.
	planned bool
}

type condOp int

const (
	opAlways condOp = iota
	opEqual
	opOneOf
	opHasPrefix
	opCompare
	opComparePaths
	opEqualPaths
	opPresent
	opEmpty
	opAnd
	opOr
	opNot
	opExactlyOne
	opAtLeastOne
)

// Eval reports whether c holds for doc, and whether that is known yet. An
// absent value is known to be absent: doc is the whole document.
func (c Condition) Eval(doc map[string]any) (holds, known bool) {
	return c.holds(scope{doc: doc})
}

// IsZero reports whether c is the zero Condition, which always holds.
func (c Condition) IsZero() bool {
	return c.op == opAlways
}

// Paths returns the paths c reads, as written.
func (c Condition) Paths() []string {
	var out []string
	switch c.op {
	case opAlways:
	case opAnd, opOr, opNot, opExactlyOne, opAtLeastOne:
		for _, child := range c.children {
			out = append(out, child.Paths()...)
		}
	case opComparePaths, opEqualPaths:
		out = append(out, c.path, c.path2)
	default:
		out = append(out, c.path)
	}
	return out
}

// String describes c, e.g. "`kind` is one of StorageV2, BlobStorage".
func (c Condition) String() string {
	quote := func(p string) string { return "`" + p + "`" }
	switch c.op {
	case opAlways:
		return "always"
	case opEqual:
		return quote(c.path) + " is " + display(c.values[0])
	case opOneOf:
		return quote(c.path) + " is one of " + joinDisplay(c.values)
	case opHasPrefix:
		return quote(c.path) + " starts with " + display(c.values[0])
	case opCompare:
		return fmt.Sprintf("%s %s %v", quote(c.path), c.cmp, c.number)
	case opComparePaths:
		return fmt.Sprintf("%s %s %s", quote(c.path), c.cmp, quote(c.path2))
	case opEqualPaths:
		return quote(c.path) + " equals " + quote(c.path2)
	case opPresent:
		return quote(c.path) + " is set"
	case opEmpty:
		return quote(c.path) + " is empty"
	case opNot:
		return "not (" + c.children[0].String() + ")"
	case opExactlyOne:
		return "exactly one of " + quotePaths(c.Paths()) + " is set"
	case opAtLeastOne:
		return "at least one of " + quotePaths(c.Paths()) + " is set"
	}
	parts := make([]string, len(c.children))
	for i, child := range c.children {
		parts[i] = "(" + child.String() + ")"
	}
	sep := " and "
	if c.op == opOr {
		sep = " or "
	}
	return strings.Join(parts, sep)
}

func joinDisplay(values []any) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = display(v)
	}
	return strings.Join(parts, ", ")
}

// scope is what conditions and message placeholders read: the document, the
// array element a ForEach requirement is visiting, and the fallback for a
// value the document omits. The fallback returns the value Azure has and
// whether that is known; without a fallback an omitted value is known to be
// absent.
type scope struct {
	doc      map[string]any
	elem     any
	fallback func(p path, raw string) (any, bool)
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

// get returns the value at r in the document, or nil when it is absent or null.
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

// value returns the effective value at r and whether it is known: the
// document's value, else, unless planned, the fallback's.
func (r ref) value(s scope, planned bool) (any, bool) {
	if v := r.get(s); v != nil || r.err != nil || r.relative || planned || s.fallback == nil {
		return v, true
	}
	return s.fallback(r.path, r.raw)
}

// decided reports whether v is a value a condition can test: known, and not
// Unknown or Hidden.
func decided(v any, known bool) bool {
	return known && !IsUnknown(v) && !IsHidden(v)
}

func (c Condition) holds(s scope) (bool, bool) {
	switch c.op {
	case opAlways:
		return true, true
	case opEqual, opOneOf, opHasPrefix, opCompare:
		v, known := newRef(c.path).value(s, c.planned)
		if !decided(v, known) {
			return false, false
		}
		return v != nil && c.test(v), true
	case opComparePaths, opEqualPaths:
		x, knownX := newRef(c.path).value(s, c.planned)
		y, knownY := newRef(c.path2).value(s, c.planned)
		if !decided(x, knownX) || !decided(y, knownY) {
			return false, false
		}
		if x == nil || y == nil {
			return false, true
		}
		if c.op == opEqualPaths {
			return equalValue(x, y), true
		}
		fx, okX := x.(float64)
		fy, okY := y.(float64)
		return okX && okY && c.cmp.apply(fx, fy), true
	case opPresent:
		v := newRef(c.path).get(s)
		if IsUnknown(v) {
			return false, false
		}
		return v != nil, true
	case opEmpty:
		switch v := newRef(c.path).get(s).(type) {
		case nil:
			return true, true
		case []any:
			return len(v) == 0, true
		case map[string]any:
			return len(v) == 0, true
		default:
			if IsUnknown(v) || IsHidden(v) {
				return false, false
			}
			return false, true
		}
	case opNot:
		holds, known := c.children[0].holds(s)
		return known && !holds, known
	}
	n := 0
	for _, child := range c.children {
		holds, known := child.holds(s)
		if !known {
			return false, false
		}
		if holds {
			n++
		}
	}
	switch c.op {
	case opAnd:
		return n == len(c.children), true
	case opOr, opAtLeastOne:
		return n > 0, true
	case opExactlyOne:
		return n == 1, true
	}
	return false, false
}

// test reports whether the condition holds for v, a known, non-null value.
func (c Condition) test(v any) bool {
	switch c.op {
	case opEqual:
		return equalValue(v, c.values[0])
	case opOneOf:
		return equalAny(v, c.values)
	case opHasPrefix:
		s, ok := v.(string)
		prefix := c.values[0].(string)
		return ok && len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
	case opCompare:
		f, ok := v.(float64)
		return ok && c.cmp.apply(f, c.number)
	}
	return false
}

// Equal holds when the value at path equals value; strings compare ignoring
// case, and Go integers equal the JSON number of the same value.
func Equal(path string, value any) Condition {
	return Condition{op: opEqual, path: path, values: []any{jsonValue(value)}}
}

// OneOf holds when the string at path equals one of values, ignoring case.
func OneOf(path string, values ...string) Condition {
	vs := make([]any, len(values))
	for i, v := range values {
		vs[i] = v
	}
	return Condition{op: opOneOf, path: path, values: vs}
}

// HasPrefix holds when the string at path starts with prefix, ignoring case,
// e.g. HasPrefix("sku.name", "Premium_").
func HasPrefix(path, prefix string) Condition {
	return Condition{op: opHasPrefix, path: path, values: []any{prefix}}
}

// Op compares two numbers.
type Op int

// Comparison operators for Compare, ComparePaths and the number changes of
// transitions.
const (
	LessThan Op = iota + 1
	AtMost
	GreaterThan
	AtLeast
)

func (o Op) apply(a, b float64) bool {
	switch o {
	case LessThan:
		return a < b
	case AtMost:
		return a <= b
	case GreaterThan:
		return a > b
	case AtLeast:
		return a >= b
	}
	return false
}

func (o Op) String() string {
	switch o {
	case LessThan:
		return "<"
	case AtMost:
		return "<="
	case GreaterThan:
		return ">"
	case AtLeast:
		return ">="
	}
	return "?"
}

// Compare holds when the number at path compares to value with op, e.g.
// Compare("properties.days", AtMost, 365).
func Compare(path string, op Op, value float64) Condition {
	return Condition{op: opCompare, path: path, cmp: op, number: value}
}

// ComparePaths holds when the number at a compares to the number at b with op.
func ComparePaths(a string, op Op, b string) Condition {
	return Condition{op: opComparePaths, path: a, path2: b, cmp: op}
}

// EqualPaths holds when the values at a and b are equal; strings compare
// ignoring case.
func EqualPaths(a, b string) Condition {
	return Condition{op: opEqualPaths, path: a, path2: b}
}

// Present holds when path has a non-null value in the planned document,
// including a Hidden one. It is not known only when the value is Unknown.
func Present(path string) Condition {
	return Condition{op: opPresent, path: path}
}

// Absent holds when path is absent or null in the planned document. It is not
// known only when the value is Unknown.
func Absent(path string) Condition {
	return Not(Present(path))
}

// Empty holds when path is absent, null, or an empty array or object in the
// planned document. It is not known when the value is Unknown or Hidden.
func Empty(path string) Condition {
	return Condition{op: opEmpty, path: path}
}

// And holds when every condition holds. It is not known when any condition is
// not known.
func And(conditions ...Condition) Condition {
	return Condition{op: opAnd, children: conditions}
}

// Or holds when any condition holds. It is not known when any condition is not
// known.
func Or(conditions ...Condition) Condition {
	return Condition{op: opOr, children: conditions}
}

// Not negates c.
func Not(c Condition) Condition {
	return Condition{op: opNot, children: []Condition{c}}
}

// Planned returns c with its value conditions reading the planned document
// only: a property the plan omits is absent, whatever Azure has.
func Planned(c Condition) Condition {
	c.planned = true
	if len(c.children) != 0 {
		children := make([]Condition, len(c.children))
		for i, child := range c.children {
			children[i] = Planned(child)
		}
		c.children = children
	}
	return c
}

func presentAll(paths []string) []Condition {
	out := make([]Condition, len(paths))
	for i, p := range paths {
		out[i] = Present(p)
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
	// ID is the rule ID, unique within the plugin. Empty means
	// "requirement:<Path>", which must then be unique.
	ID   string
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

// RuleID returns the ID of the rule r declares: ID, or "requirement:<Path>".
func (r Requirement) RuleID() string {
	if r.ID != "" {
		return r.ID
	}
	p := r.Path
	if strings.HasPrefix(p, ".") {
		p = r.each + "[]" + p
	}
	return KindRequirement.ID(p)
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
	return Requirement{Path: paths[0], Then: Condition{op: opExactlyOne, children: presentAll(paths)},
		Message: fmt.Sprintf("is one of %s, of which exactly one must be set", quotePaths(paths))}
}

// AtLeastOneOf requires that at least one of paths is set. Findings are at the
// first path.
func AtLeastOneOf(paths ...string) Requirement {
	return Requirement{Path: paths[0], Then: Condition{op: opAtLeastOne, children: presentAll(paths)},
		Message: fmt.Sprintf("is one of %s, of which at least one must be set", quotePaths(paths))}
}

func quotePaths(paths []string) string {
	return "`" + strings.Join(paths, "`, `") + "`"
}

var placeholder = regexp.MustCompile(`\{([A-Za-z0-9_.]+)\}`)

// paths returns every path r reads as written: Path, the paths of When and
// Then, and the message placeholders.
func (r Requirement) paths() []string {
	out := append([]string{r.Path}, r.When.Paths()...)
	out = append(out, r.Then.Paths()...)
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
	if r.Then.IsZero() {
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

// checkRequirements evaluates the requirements that apply to d against the
// planned document, in order.
func checkRequirements(d Diff, requirements []Requirement, fallback func(path, string) (any, bool)) []Finding {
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
	return append(out, Finding{Rule: r.RuleID(), Path: path, Message: expandPaths(r.Message, s), Severity: r.Severity})
}

// expandPaths replaces {<path>} in message with the effective value at path.
func expandPaths(message string, s scope) string {
	return placeholder.ReplaceAllStringFunc(message, func(m string) string {
		v, known := newRef(m[1:len(m)-1]).value(s, false)
		if !decided(v, known) || v == nil {
			return m
		}
		return display(v)
	})
}
