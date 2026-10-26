package plugins

import (
	"reflect"
)

// Unknown stands in for a value Terraform does not know until apply. Checks
// never receive it; ForceNew treats an unknown planned value as a change.
var Unknown any = unknownValue{}

type unknownValue struct{}

// IsUnknown reports whether v is Unknown.
func IsUnknown(v any) bool {
	_, ok := v.(unknownValue)
	return ok
}

// Finding is a rule outcome at a concrete ARM path, e.g.
// "properties.accessPolicies[0].objectId".
type Finding struct {
	Path    string
	Message string
}

// Validate runs the Validate rules against an ARM request document.
func (p *Plugin) Validate(doc map[string]any) []Finding {
	var out []Finding
	for _, rule := range p.validate {
		rule.path.visit(doc, func(at string, v any) {
			if v == nil || IsUnknown(v) {
				return
			}
			for _, check := range rule.checks {
				if err := check.Check(v); err != nil {
					out = append(out, Finding{Path: at, Message: err.Error()})
				}
			}
		})
	}
	return out
}

// Diff holds the two ARM documents a plan-time decision compares. Prior is nil
// when the resource is being created. Otherwise it is what azapi_resource last
// applied: the configured body, not the full remote resource, so a property the
// configuration never set is absent from Prior.
type Diff struct {
	Prior   map[string]any
	Planned map[string]any
}

// DiffResult is the outcome of plan-time rules.
type DiffResult struct {
	// Replace lists changes the API cannot apply in place.
	Replace []Finding
	// Findings lists planned values the API will reject.
	Findings []Finding
}

// PlanDiff applies ForceNew, Requirements, Transitions (ordered by path) and
// CustomizeDiff, in that order. A ForceNew path triggers when the planned
// document sets it to a value that differs from Prior or is unknown; removing it
// from the configuration leaves the remote value alone and does not.
func (p *Plugin) PlanDiff(d Diff) DiffResult {
	var out DiffResult
	if d.Prior != nil {
		for i, fp := range p.forceNew {
			planned, set := fp.lookup(d.Planned)
			if !set {
				continue
			}
			if prior, had := fp.lookup(d.Prior); had && !IsUnknown(planned) && reflect.DeepEqual(prior, planned) {
				continue
			}
			out.Replace = append(out.Replace, Finding{
				Path:    p.Rules.ForceNew[i],
				Message: "cannot be changed in place, so the resource must be replaced",
			})
		}
	}
	out.Findings = append(out.Findings, checkRequirements(d.Planned, p.Rules.Requirements)...)
	for _, t := range p.transitions {
		r := t.check(d)
		out.Replace = append(out.Replace, r.Replace...)
		out.Findings = append(out.Findings, r.Findings...)
	}
	if p.Rules.CustomizeDiff != nil {
		custom := p.Rules.CustomizeDiff(d)
		out.Replace = append(out.Replace, custom.Replace...)
		out.Findings = append(out.Findings, custom.Findings...)
	}
	return out
}

// Put is the request azapi_resource is about to send.
type Put struct {
	// Body is the request body. BeforePut edits it in place.
	Body map[string]any
	// Remote is the resource as Azure returns it before an update; nil on create.
	Remote map[string]any
}
