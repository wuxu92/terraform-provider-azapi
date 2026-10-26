package plugins

import (
	"fmt"
	"strings"
)

// ValueState is one side of a planned change to a single property.
type ValueState struct {
	// Value is the string value; empty unless Set.
	Value string
	// Set is true when the property holds a known, non-null string.
	Set bool
	// Unknown is true when the planned value won't be known until apply.
	Unknown bool
	// Creating is true on the prior side when the resource is being created.
	Creating bool
}

// ValueMatch selects the prior or planned side of a Transition.
type ValueMatch func(ValueState) bool

// Is matches a known value equal to one of values, ignoring case.
func Is(values ...string) ValueMatch {
	return func(s ValueState) bool { return s.Set && equalFoldAny(s.Value, values...) }
}

// IsNot matches a known value equal to none of values, ignoring case.
func IsNot(values ...string) ValueMatch {
	return func(s ValueState) bool { return s.Set && !equalFoldAny(s.Value, values...) }
}

// Unset matches a prior side without a value: the resource is being created,
// or the previous configuration did not set the property.
var Unset ValueMatch = func(s ValueState) bool { return !s.Set }

// Creating matches the prior side when the resource is being created.
var Creating ValueMatch = func(s ValueState) bool { return s.Creating }

// IsUnknownValue matches a planned value that won't be known until apply.
var IsUnknownValue ValueMatch = func(s ValueState) bool { return s.Unknown }

// Outcome is what a matching Transition does with a change. The zero value is
// invalid, so a Transition without an Outcome fails NewRegistry.
type Outcome int

const (
	// Allow accepts the change and stops evaluating transitions.
	Allow Outcome = iota + 1
	// Reject reports a finding: the API refuses the change.
	Reject
	// Replace plans a replacement: the API cannot apply the change in place.
	Replace
)

// Transition is a rule for a change of one string property. From and To match
// the prior and planned sides; nil matches anything.
type Transition struct {
	From, To ValueMatch
	Outcome  Outcome
	// Message reads as a predicate on the property; {from} and {to} are
	// replaced by the prior and planned values. Required for Reject and
	// Replace.
	Message string
}

func (t Transition) validate() error {
	switch t.Outcome {
	case Allow:
		return nil
	case Reject, Replace:
		if t.Message == "" {
			return fmt.Errorf("message is empty")
		}
		return nil
	}
	return fmt.Errorf("outcome is not Allow, Reject or Replace")
}

type transitionRule struct {
	raw         string
	path        path
	transitions []Transition
}

// check applies the first transition matching the change of the property, or
// allows the change when none matches. Nothing is checked when the property is
// unchanged (ignoring case) or absent from the plan.
func (r transitionRule) check(d Diff) DiffResult {
	planned := valueState(d.Planned, r.path)
	if !planned.Set && !planned.Unknown {
		return DiffResult{}
	}
	prior := valueState(d.Prior, r.path)
	prior.Creating = d.Prior == nil
	if prior.Set && planned.Set && strings.EqualFold(prior.Value, planned.Value) {
		return DiffResult{}
	}
	for _, t := range r.transitions {
		if (t.From != nil && !t.From(prior)) || (t.To != nil && !t.To(planned)) {
			continue
		}
		finding := Finding{Path: r.raw, Message: strings.NewReplacer("{from}", prior.Value, "{to}", planned.Value).Replace(t.Message)}
		switch t.Outcome {
		case Reject:
			return DiffResult{Findings: []Finding{finding}}
		case Replace:
			return DiffResult{Replace: []Finding{finding}}
		}
		return DiffResult{}
	}
	return DiffResult{}
}

func valueState(doc map[string]any, p path) ValueState {
	v, _ := p.lookup(doc)
	if IsUnknown(v) {
		return ValueState{Unknown: true}
	}
	s, ok := v.(string)
	return ValueState{Value: s, Set: ok}
}
