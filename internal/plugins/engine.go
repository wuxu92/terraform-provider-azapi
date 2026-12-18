package plugins

import (
	"errors"
	"slices"
	"strings"

	aztypes "github.com/Azure/terraform-provider-azapi/internal/azure/types"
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

// Hidden stands in for a value the configuration sets in sensitive_body: it
// is present, but rules never see it. Present holds for it, value conditions
// and checks skip it, and ForceNew and Transitions ignore it.
var Hidden any = hiddenValue{}

type hiddenValue struct{}

// IsHidden reports whether v is Hidden.
func IsHidden(v any) bool {
	_, ok := v.(hiddenValue)
	return ok
}

// Severity tells azapi_resource how to report a finding.
type Severity int

const (
	// Error findings are errors when the plugin is enforced and warnings
	// otherwise.
	Error Severity = iota
	// Warning findings are always warnings.
	Warning
)

// Finding is a rule outcome at a concrete ARM path, e.g.
// "properties.accessPolicies[0].objectId". Rule is the ID of the rule that
// produced it; see RuleInfo.
type Finding struct {
	Rule     string
	Path     string
	Message  string
	Severity Severity
}

// Validate runs the Validate and Deprecated rules against an ARM request
// document. def is the bicep definition of the configured API version, which
// KnownValues reads; KnownValues checks are skipped when it is nil.
// KnownValues findings are warnings: Azure may accept a value its definition
// does not list yet.
func (p *Plugin) Validate(doc map[string]any, def *aztypes.ResourceType) []Finding {
	var out []Finding
	for _, rule := range p.validate {
		checks := rule.checksFor(def)
		rule.path.visit(doc, func(at string, v any) {
			if v == nil || IsUnknown(v) || IsHidden(v) {
				return
			}
			for _, check := range checks {
				if err := check.check.Check(v); err != nil {
					out = append(out, Finding{Rule: rule.id, Path: at, Message: err.Error(), Severity: check.severity})
				}
			}
		})
	}
	return out
}

// checksFor returns the checks of r with KnownValues bound to the values def
// declares at the rule's path; without def, they are dropped.
func (r validateRule) checksFor(def *aztypes.ResourceType) []severityCheck {
	if !r.known {
		return r.checks
	}
	out := make([]severityCheck, 0, len(r.checks))
	for _, check := range r.checks {
		if k, ok := check.check.(knownValues); ok {
			if def == nil {
				continue
			}
			check.check = k.bind(declaredValues(def, r.path))
		}
		out = append(out, check)
	}
	return out
}

// deprecation is the check of a Deprecated path: any value is reported.
func deprecation(message string) Check {
	err := errors.New(message)
	return CheckFunc(func(any) error { return err })
}

// Diff holds the documents a plan-time decision compares.
//
//   - Prior is nil when the resource is being created. Otherwise it is the
//     state body azapi_resource last refreshed: configured paths only, so a
//     property the configuration never set is absent from Prior.
//   - Planned is the planned document.
//   - Remote holds the values Azure had at the last read for the paths the
//     rules read (see RemoteDocument). It is nil when no such read is
//     available for the current rules: then a property Prior lacks has no
//     known value in Azure, and rules that need it are skipped.
//   - Date is the evaluation date (YYYY-MM-DD) for Retired; when it is empty,
//     only retirements without Since apply.
//   - Ignored lists the resource's ignore_body_changes paths. ForceNew,
//     Transitions and CustomizeDiff rules at or under one of them do not run:
//     an ignored property never decides a replacement, even when its planned
//     value is not known because an ancestor is not.
type Diff struct {
	Prior   map[string]any
	Planned map[string]any
	Remote  map[string]any
	Date    string
	Ignored []string
}

// ignores reports whether raw, a flat ARM path, is at or under an ignored
// path of d.
func (d Diff) ignores(raw string) bool {
	for _, ig := range d.Ignored {
		if raw == ig || strings.HasPrefix(raw, ig+".") {
			return true
		}
	}
	return false
}

func lookupValue(doc map[string]any, p path) any {
	v, _ := p.lookup(doc)
	return v
}

// priorSide returns the value Azure has at p and whether it is known: nothing
// on create; on update the prior value, else the remote value; when the remote
// values are available but lack the property, Rules.Defaults. Without remote
// values, a property Prior lacks is not known.
func (p *Plugin) priorSide(d Diff, at path, raw string) (any, bool) {
	if d.Prior == nil {
		return nil, true
	}
	if v := lookupValue(d.Prior, at); v != nil {
		return v, true
	}
	if d.Remote == nil {
		return nil, false
	}
	if v := lookupValue(d.Remote, at); v != nil {
		return v, true
	}
	return jsonValue(p.Rules.Defaults[raw]), true
}

// fallback returns what a value condition reads for a property the planned
// document omits: the remote value when the remote values are available, the
// prior value without them, and Rules.Defaults when Azure has none. On create
// Azure has none. On update without remote values, a property Prior lacks is
// not known.
func (p *Plugin) fallback(d Diff) func(at path, raw string) (any, bool) {
	return func(at path, raw string) (any, bool) {
		switch {
		case d.Remote != nil:
			if v := lookupValue(d.Remote, at); v != nil {
				return v, true
			}
		case d.Prior != nil:
			if v := lookupValue(d.Prior, at); v != nil {
				return v, true
			}
			return nil, false
		}
		return jsonValue(p.Rules.Defaults[raw]), true
	}
}

// DiffResult is the outcome of plan-time rules.
type DiffResult struct {
	// Replace lists changes the API cannot apply in place.
	Replace []Finding
	// Findings lists planned values the API will reject, and warnings.
	Findings []Finding
}

// add appends the outcomes of more to r.
func (r *DiffResult) add(more DiffResult) {
	r.Replace = append(r.Replace, more.Replace...)
	r.Findings = append(r.Findings, more.Findings...)
}

// PlanDiff applies ForceNew, Requirements, Transitions (ordered by path),
// Retired and CustomizeDiff, in that order.
//
// A ForceNew path triggers on update when the planned document sets it to a
// value that is not the same as the value Azure has (see priorSide and same),
// or to Unknown. A null or omitted planned value leaves the remote value alone
// and does not trigger, and neither does a property whose value in Azure is
// not known, or known only to be set (see presenceOnly): missing data never
// plans a replacement.
func (p *Plugin) PlanDiff(d Diff) DiffResult {
	return p.planDiff(d, func(string) bool { return false })
}

// planDiff is PlanDiff without the rules skip reports, and with the
// equivalences it reports left out of same.
func (p *Plugin) planDiff(d Diff, skip func(id string) bool) DiffResult {
	var out DiffResult
	if d.Prior != nil {
		for i, fp := range p.forceNew {
			raw := p.Rules.ForceNew[i]
			id := KindForceNew.ID(raw)
			if skip(id) || d.ignores(raw) {
				continue
			}
			planned := lookupValue(d.Planned, fp)
			if planned == nil || IsHidden(planned) {
				continue
			}
			prior, known := p.priorSide(d, fp, raw)
			if !known || presenceOnly(d, fp) {
				continue
			}
			finding := Finding{Rule: id, Path: raw, Message: "cannot be changed in place, so the resource must be replaced"}
			if IsUnknown(planned) {
				finding.Message = "may change, which requires replacing the resource"
			} else if prior != nil && p.same(raw, planned, prior, skip) {
				continue
			}
			out.Replace = append(out.Replace, finding)
		}
	}
	requirements := checkRequirements(d, p.Rules.Requirements, p.fallback(d))
	out.Findings = append(out.Findings, slices.DeleteFunc(requirements, func(f Finding) bool { return skip(f.Rule) })...)
	for _, t := range p.transitions {
		if !d.ignores(t.raw) {
			t.check(p, d, skip, &out)
		}
	}
	for _, r := range p.retired {
		if !skip(KindRetired.ID(r.Path)) {
			r.check(p, d, d.Date, &out)
		}
	}
	for _, c := range p.Rules.CustomizeDiff {
		if skip(c.ID) || d.ignores(c.Path) {
			continue
		}
		result := c.Check(d)
		if !c.Replace {
			result.Replace = nil
		}
		for _, list := range [][]Finding{result.Replace, result.Findings} {
			for i := range list {
				list[i].Rule = c.ID
			}
		}
		out.add(result)
	}
	return out
}

// same reports whether a planned and a prior value at a flat ARM path are the
// same value: equal (strings ignoring case), or equivalent per a
// Rules.Equivalent rule skip does not report.
func (p *Plugin) same(at string, planned, prior any, skip func(id string) bool) bool {
	if equalValue(planned, prior) {
		return true
	}
	eq, ok := p.equivalent[at]
	return ok && !skip(eq.id) && eq.fn(planned, prior)
}

// RemoteDocument returns the values of remote, the resource as GET returns
// it, at the paths the plan-time rules read on Azure's side: RemotePaths,
// ForceNew, Transitions, Retired and the paths requirement conditions read.
// azapi_resource keeps them until the next plan as Diff.Remote. An object is
// kept as an empty object holding only the kept paths under it: the rules
// learn that it is set, not its other values (see presenceOnly). It returns
// nil when the rules read no such path.
func (p *Plugin) RemoteDocument(remote any) map[string]any {
	if len(p.remote) == 0 {
		return nil
	}
	body, _ := remote.(map[string]any)
	out := map[string]any{}
	for _, rp := range p.remote {
		switch v := lookupValue(body, rp).(type) {
		case nil:
		case map[string]any:
			rp.setIfAbsent(out, map[string]any{})
		default:
			rp.set(out, Copy(v))
		}
	}
	return out
}

// presenceOnly reports whether the value Azure has at p comes from d.Remote
// as an object, of which RemoteDocument keeps only the kept paths under it:
// it is known to be set, but not its value.
func presenceOnly(d Diff, at path) bool {
	if d.Prior == nil || d.Remote == nil || lookupValue(d.Prior, at) != nil {
		return false
	}
	_, ok := lookupValue(d.Remote, at).(map[string]any)
	return ok
}

// Equivalent reports whether a configured value and the remote value at an
// ARM path are the same value written differently, per Rules.Equivalent. The
// path has no array markers: array elements share the array's path, as in
// utils.UpdateJsonOption.
func (p *Plugin) Equivalent(at string, config, remote any) bool {
	eq, ok := p.equivalent[at]
	return ok && eq.fn(config, remote)
}

// ListKeys returns Rules.ListKeys keyed by paths without array markers, the
// form list_unique_id_property takes. Callers must not modify it.
func (p *Plugin) ListKeys() map[string]string {
	return p.listKeys
}
