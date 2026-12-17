package acceptance

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

type evidenceKind int

const (
	evidenceNone evidenceKind = iota
	evidenceRejects
	evidenceIgnores
	evidenceAccepts
)

// Evidence is what Azure does with the request the rules of a case stand in
// the way of: the off-half of the case sends it with those rules disabled.
// For a diagnostics case, schema validation is disabled too, so the request
// reaches Azure.
type Evidence struct {
	kind    evidenceKind
	pattern string
	reason  string
	checks  []RemoteCheck
}

// AzureRejects expects the apply to fail with an error matching pattern, a
// regular expression, e.g. the ARM error code.
func AzureRejects(pattern string) Evidence {
	return Evidence{kind: evidenceRejects, pattern: pattern}
}

// AzureIgnores expects the apply to succeed without Azure taking the
// configuration: the next plan is not empty, and checks hold for the
// resource as Azure returns it.
func AzureIgnores(checks ...RemoteCheck) Evidence {
	return Evidence{kind: evidenceIgnores, checks: checks}
}

// AzureAccepts expects the apply to succeed with an empty next plan, and
// checks to hold for the resource as Azure returns it: Azure takes the
// request, e.g. a value a warning advises against. It is not evidence for an
// error: an error stands in the way of a request Azure fails or ignores, so
// RequireCoverage rejects AzureAccepts on FlagsOnCreate and RejectsChange
// cases. On a ReplacesOnChange or request case it shows what Azure does with
// a request the rules leave alone, e.g. an update that omits an unchanged
// read-only value; each rule of such a case needs another case whose
// evidence is AzureRejects or AzureIgnores, the request the rule exists for.
func AzureAccepts(checks ...RemoteCheck) Evidence {
	return Evidence{kind: evidenceAccepts, checks: checks}
}

// NoEvidence records why a warning has no Azure counterpart to show, e.g.
// Azure accepts the value and the warning is advice.
func NoEvidence(reason string) Evidence {
	return Evidence{kind: evidenceNone, reason: reason}
}

func (e Evidence) String() string {
	switch e.kind {
	case evidenceRejects:
		return fmt.Sprintf("Azure rejects (%s)", e.pattern)
	case evidenceIgnores:
		return "Azure ignores"
	case evidenceAccepts:
		return "Azure accepts"
	}
	return "no evidence: " + e.reason
}

type remoteKind int

const (
	remoteEqual remoteKind = iota
	remoteAbsent
	remoteLen
)

// RemoteCheck is an assertion on the resource as Azure returns it.
type RemoteCheck struct {
	kind remoteKind
	path string
	want any
	n    int
}

// Remote requires the value at path to equal want, compared in its JSON
// form. path is dot-separated with [i] for array elements, e.g.
// "properties.accessPolicies[0].objectId". want may hold Ref values, e.g.
// Expr("lower(azapi_resource.subnet.id)", ...): the live check reads them
// from an output of the step.
func Remote(path string, want any) RemoteCheck {
	return RemoteCheck{kind: remoteEqual, path: path, want: want}
}

// RemoteAbsent requires no value at path.
func RemoteAbsent(path string) RemoteCheck {
	return RemoteCheck{kind: remoteAbsent, path: path}
}

// RemoteLen requires an array of n elements at path.
func RemoteLen(path string, n int) RemoteCheck {
	return RemoteCheck{kind: remoteLen, path: path, n: n}
}

func (c RemoteCheck) String() string {
	switch c.kind {
	case remoteAbsent:
		return fmt.Sprintf("%s is absent", c.path)
	case remoteLen:
		return fmt.Sprintf("%s has %d elements", c.path, c.n)
	}
	return fmt.Sprintf("%s = %v", c.path, c.want)
}

// output is the name of the output a live step resolves the i-th check's
// want with.
func checkOutput(i int) string {
	return fmt.Sprintf("remote_check_%d", i)
}

// outputs renders the outputs the live checks read.
func outputs(checks []RemoteCheck) string {
	var b strings.Builder
	for i, c := range checks {
		if c.kind == remoteEqual && containsRef(c.want) {
			fmt.Fprintf(&b, "\noutput %q {\n  value = %s\n}\n", checkOutput(i), hcl(c.want, 2))
		}
	}
	return b.String()
}

// resolved returns the checks with each Ref resolved by outputs, the step's
// output values.
func resolved(checks []RemoteCheck, outputs map[string]any) ([]RemoteCheck, error) {
	out := make([]RemoteCheck, len(checks))
	for i, c := range checks {
		out[i] = c
		if c.kind == remoteEqual && containsRef(c.want) {
			v, ok := outputs[checkOutput(i)]
			if !ok {
				return nil, fmt.Errorf("output %s for %s is missing", checkOutput(i), c.path)
			}
			out[i].want = v
		}
	}
	return out, nil
}

func (c RemoteCheck) check(remote any) error {
	segments, err := parseRemotePath(c.path)
	if err != nil {
		return err
	}
	got, found := lookupRemote(remote, segments)
	switch c.kind {
	case remoteAbsent:
		if found && got != nil {
			return fmt.Errorf("Azure has %s = %s, want it absent", c.path, jsonString(got))
		}
	case remoteLen:
		list, ok := got.([]any)
		if !ok || len(list) != c.n {
			return fmt.Errorf("Azure has %s = %s, want %d elements", c.path, jsonString(got), c.n)
		}
	default:
		if !found || !reflect.DeepEqual(normalize(got), normalize(document(c.want))) {
			return fmt.Errorf("Azure has %s = %s, want %s", c.path, jsonString(got), jsonString(document(c.want)))
		}
	}
	return nil
}

// apply sets the value c requires in doc, for the remote document of an
// offline evaluation.
func (c RemoteCheck) apply(doc M) error {
	segments, err := parseRemotePath(c.path)
	if err != nil {
		return err
	}
	switch c.kind {
	case remoteEqual:
		return setRemote(doc, segments, document(c.want))
	case remoteAbsent:
		return setRemote(doc, segments, nil)
	}
	return fmt.Errorf("%s: a length check cannot describe the remote document", c.path)
}

func checkRemote(remote any, checks []RemoteCheck) error {
	var problems []string
	for _, c := range checks {
		if err := c.check(remote); err != nil {
			problems = append(problems, err.Error())
		}
	}
	if len(problems) != 0 {
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

// segment is a key, or an index when key is empty.
type segment struct {
	key   string
	index int
}

var indexPattern = regexp.MustCompile(`^([^\[\]]*)((?:\[\d+\])*)$`)

func parseRemotePath(raw string) ([]segment, error) {
	var out []segment
	for _, part := range strings.Split(raw, ".") {
		m := indexPattern.FindStringSubmatch(part)
		if m == nil || m[1] == "" {
			return nil, fmt.Errorf("path %q: malformed segment %q", raw, part)
		}
		out = append(out, segment{key: m[1]})
		for _, idx := range regexp.MustCompile(`\d+`).FindAllString(m[2], -1) {
			i, _ := strconv.Atoi(idx)
			out = append(out, segment{index: i})
		}
	}
	return out, nil
}

func lookupRemote(v any, segments []segment) (any, bool) {
	for _, s := range segments {
		if s.key != "" {
			m, ok := v.(map[string]any)
			if !ok {
				return nil, false
			}
			if v, ok = m[s.key]; !ok {
				return nil, false
			}
			continue
		}
		list, ok := v.([]any)
		if !ok || s.index >= len(list) {
			return nil, false
		}
		v = list[s.index]
	}
	return v, true
}

// setRemote sets, or with v nil deletes, the value at segments; the
// containers on the way must exist except for the last object.
func setRemote(doc M, segments []segment, v any) error {
	var cur any = doc
	for i, s := range segments {
		last := i == len(segments)-1
		if s.key != "" {
			m, ok := cur.(map[string]any)
			if !ok {
				return fmt.Errorf("%q is not inside an object", s.key)
			}
			if last {
				if v == nil {
					delete(m, s.key)
				} else {
					m[s.key] = v
				}
				return nil
			}
			next, ok := m[s.key]
			if !ok {
				next = M{}
				m[s.key] = next
			}
			cur = next
			continue
		}
		list, ok := cur.([]any)
		if !ok || s.index >= len(list) {
			return fmt.Errorf("index %d is outside the array", s.index)
		}
		if last {
			list[s.index] = v
			return nil
		}
		cur = list[s.index]
	}
	return nil
}

// normalize returns v as encoding/json decodes it.
func normalize(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return v
	}
	return out
}

// sameJSON reports whether a and b have the same JSON form.
func sameJSON(a, b any) bool {
	return reflect.DeepEqual(normalize(a), normalize(b))
}

func jsonString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}
