package plugins

import (
	"fmt"
	"strings"
	"time"
)

// ValueState is one side of a planned change to a single property.
type ValueState struct {
	// Raw is the value in its encoding/json shape; nil unless Set.
	Raw any
	// Value is Raw formatted for messages; empty unless Set.
	Value string
	// Set is true when the property holds a known, non-null value.
	Set bool
	// Unknown is true when the planned value won't be known until apply.
	Unknown bool
	// Creating is true on the prior side when the resource is being created.
	Creating bool
	// Removed is true on the planned side when the plan omits a property the
	// prior side has.
	Removed bool
}

// ValueMatch selects the prior or planned side of a Transition.
type ValueMatch func(ValueState) bool

// Is matches a known value equal to one of values: strings ignoring case, Go
// integers as JSON numbers, booleans exactly.
func Is(values ...any) ValueMatch {
	want := jsonValues(values)
	return func(s ValueState) bool { return s.Set && equalAny(s.Raw, want) }
}

// IsNot matches a known value equal to none of values, compared as Is does.
func IsNot(values ...any) ValueMatch {
	is := Is(values...)
	return func(s ValueState) bool { return s.Set && !is(s) }
}

var (
	// IsTrue matches the boolean true.
	IsTrue = Is(true)
	// IsFalse matches the boolean false.
	IsFalse = Is(false)
)

// IsSet matches a known, non-null value.
var IsSet ValueMatch = func(s ValueState) bool { return s.Set }

// Unset matches a prior side without a value: the resource is being created,
// or neither the previous configuration nor the remote values have the
// property.
var Unset ValueMatch = func(s ValueState) bool { return !s.Set }

// Creating matches the prior side when the resource is being created.
var Creating ValueMatch = func(s ValueState) bool { return s.Creating }

// IsUnknownValue matches a planned value that won't be known until apply.
var IsUnknownValue ValueMatch = func(s ValueState) bool { return s.Unknown }

// Removed matches a planned side that omits a property the prior side has.
// Removals reach only transitions whose To is set, so rules that leave To nil
// never see them.
var Removed ValueMatch = func(s ValueState) bool { return s.Removed }

// ChangeMatch matches the prior and planned sides together.
type ChangeMatch func(prior, planned ValueState) bool

// Decreased matches a number that gets smaller.
var Decreased = numberChange(LessThan)

// Increased matches a number that gets larger.
var Increased = numberChange(GreaterThan)

// Downgrade matches a string that moves earlier in order, ignoring case, e.g.
// Downgrade("Basic", "Standard", "Premium"). Values not in order never match.
func Downgrade(order ...string) ChangeMatch {
	return rankChange(order, LessThan)
}

// Upgrade matches a string that moves later in order, ignoring case.
func Upgrade(order ...string) ChangeMatch {
	return rankChange(order, GreaterThan)
}

// numberChange matches a number whose planned value compares to its prior
// value with op.
func numberChange(op Op) ChangeMatch {
	return func(prior, planned ValueState) bool {
		a, okA := prior.Raw.(float64)
		b, okB := planned.Raw.(float64)
		return okA && okB && op.apply(b, a)
	}
}

// rankChange matches a string whose planned position in order compares to its
// prior position with op. Values not in order never match.
func rankChange(order []string, op Op) ChangeMatch {
	rank := func(s ValueState) int {
		if v, ok := s.Raw.(string); ok {
			for i, o := range order {
				if strings.EqualFold(v, o) {
					return i
				}
			}
		}
		return -1
	}
	return func(prior, planned ValueState) bool {
		from, to := rank(prior), rank(planned)
		return from >= 0 && to >= 0 && op.apply(float64(to), float64(from))
	}
}

// Outcome is what a matching Transition does with a change. The zero value is
// invalid, so a Transition without an Outcome fails NewRegistry.
type Outcome int

const (
	// Allow accepts the change and stops evaluating transitions.
	Allow Outcome = iota + 1
	// Reject reports a finding: the API refuses the change, and a new resource
	// could not take the planned value either, e.g. the API refuses it on
	// create, or the deleted resource keeps the name.
	Reject
	// Replace plans a replacement: the API cannot apply the change in place,
	// but creates a resource with the planned value.
	Replace
	// Warn reports a warning finding: the API accepts the change, but not with
	// the effect the configuration suggests.
	Warn
)

// Transition is a rule for a change of one property. From and To match the
// prior and planned sides, Change matches both together; nil matches anything.
type Transition struct {
	From, To ValueMatch
	Change   ChangeMatch
	Outcome  Outcome
	// Message reads as a predicate on the property; {from} and {to} are
	// replaced by the prior and planned values. Required unless Outcome is
	// Allow.
	Message string
}

// Immutable rejects any change once the property has a value; a planned value
// that is not known yet is allowed. Use it when replacing the resource would
// not help either, e.g. a Key Vault retention period: the deleted vault keeps
// its name. For a property a new resource can take, use Rules.ForceNew.
func Immutable(message string) []Transition {
	return []Transition{
		{To: IsUnknownValue, Outcome: Allow},
		{From: IsSet, Outcome: Reject, Message: message},
	}
}

// OneWay applies outcome to a change from `from` to `to`, e.g.
// OneWay(true, false, Replace, "…").
func OneWay(from, to any, outcome Outcome, message string) Transition {
	return Transition{From: Is(from), To: Is(to), Outcome: outcome, Message: message}
}

// NoDecrease applies outcome to a number that gets smaller.
func NoDecrease(outcome Outcome, message string) Transition {
	return Transition{Change: Decreased, Outcome: outcome, Message: message}
}

// NoDowngrade applies outcome to a string that moves earlier in order.
func NoDowngrade(order []string, outcome Outcome, message string) Transition {
	return Transition{Change: Downgrade(order...), Outcome: outcome, Message: message}
}

func (t Transition) validate() error {
	switch t.Outcome {
	case Allow:
		return nil
	case Reject, Replace, Warn:
		if t.Message == "" {
			return fmt.Errorf("message is empty")
		}
		return nil
	}
	return fmt.Errorf("outcome is not Allow, Reject, Replace or Warn")
}

func (t Transition) matches(prior, planned ValueState) bool {
	if planned.Removed && t.To == nil {
		return false
	}
	return (t.From == nil || t.From(prior)) && (t.To == nil || t.To(planned)) && (t.Change == nil || t.Change(prior, planned))
}

type transitionRule struct {
	raw         string
	path        path
	transitions []Transition
}

// check applies the first transition matching the change of the property, or
// allows the change when none matches. Nothing is checked when the property is
// unchanged (see Plugin.same), absent from both sides, Hidden, or when the
// value Azure has is not known (see Plugin.priorSide). A removal is a planned
// side that omits a property the previous configuration set.
func (r transitionRule) check(p *Plugin, d Diff, out *DiffResult) {
	plannedValue := lookupValue(d.Planned, r.path)
	if IsHidden(plannedValue) {
		return
	}
	priorValue, known := p.priorSide(d, r.path, r.raw)
	if !known {
		return
	}
	planned := valueState(plannedValue)
	prior := valueState(priorValue)
	prior.Creating = d.Prior == nil
	switch {
	case planned.Unknown:
	case planned.Set:
		if prior.Set && p.same(r.raw, planned.Raw, prior.Raw) {
			return
		}
	case prior.Set && lookupValue(d.Prior, r.path) != nil:
		planned.Removed = true
	default:
		return
	}
	for _, t := range r.transitions {
		if !t.matches(prior, planned) {
			continue
		}
		finding := Finding{Rule: KindTransition.ID(r.raw), Path: r.raw,
			Message: strings.NewReplacer("{from}", prior.Value, "{to}", planned.Value).Replace(t.Message)}
		switch t.Outcome {
		case Reject:
			out.Findings = append(out.Findings, finding)
		case Warn:
			finding.Severity = Warning
			out.Findings = append(out.Findings, finding)
		case Replace:
			out.Replace = append(out.Replace, finding)
		}
		return
	}
}

func valueState(v any) ValueState {
	switch {
	case IsUnknown(v):
		return ValueState{Unknown: true}
	case v == nil:
		return ValueState{}
	}
	return ValueState{Raw: v, Value: display(v), Set: true}
}

// Retirement is a value Azure no longer accepts for new configurations, or,
// with Severity Warning, one it still accepts but no longer honors or advises
// against.
type Retirement struct {
	Path   string
	Values []string
	// Since is the date (YYYY-MM-DD) the retirement takes effect; empty means
	// it already has.
	Since string
	// Message explains the retirement, e.g. "use TLS1_2".
	Message string
	// Severity Warning reports the value as a warning even when the plan
	// introduces it, for a value Azure still accepts.
	Severity Severity
}

func (r Retirement) validate() error {
	if len(r.Values) == 0 || r.Message == "" {
		return fmt.Errorf("values and message must be set")
	}
	if r.Since != "" {
		if _, err := time.Parse(time.DateOnly, r.Since); err != nil {
			return fmt.Errorf("since: %w", err)
		}
	}
	return nil
}

type retirementRule struct {
	path path
	Retirement
}

// check reports a planned retired value on or after Since: an error when the
// plan introduces it, a warning when Azure already has it or r.Severity is
// Warning. today is the evaluation date; when it is empty, only retirements
// without Since apply.
func (r retirementRule) check(p *Plugin, d Diff, today string, out *DiffResult) {
	if r.Since != "" && (today == "" || r.Since > today) {
		return
	}
	planned, _ := lookupValue(d.Planned, r.path).(string)
	if !equalFoldAny(planned, r.Values...) {
		return
	}
	finding := Finding{Rule: KindRetired.ID(r.Path), Path: r.Path, Message: fmt.Sprintf("is %s, which is retired: %s", planned, r.Message)}
	prior, _ := p.priorSide(d, r.path, r.Path)
	if s, _ := prior.(string); r.Severity == Warning || strings.EqualFold(s, planned) {
		finding.Severity = Warning
	}
	out.Findings = append(out.Findings, finding)
}
