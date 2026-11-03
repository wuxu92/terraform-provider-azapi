package plugins

import (
	"errors"
	"time"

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
// "properties.accessPolicies[0].objectId".
type Finding struct {
	Path     string
	Message  string
	Severity Severity
}

// Validate runs the Validate and Deprecated rules against an ARM request
// document. def is the bicep definition of the configured API version, which
// KnownValues reads; KnownValues checks are skipped when it is nil.
func (p *Plugin) Validate(doc map[string]any, def *aztypes.ResourceType) []Finding {
	var out []Finding
	for _, rule := range p.validate {
		checks := rule.checksFor(def)
		rule.path.visit(doc, func(at string, v any) {
			if v == nil || IsUnknown(v) {
				return
			}
			for _, check := range checks {
				if err := check.Check(v); err != nil {
					out = append(out, Finding{Path: at, Message: err.Error(), Severity: rule.severity})
				}
			}
		})
	}
	return out
}

// checksFor returns the checks of r with KnownValues bound to the values def
// declares at the rule's path; without def, they are dropped.
func (r validateRule) checksFor(def *aztypes.ResourceType) []Check {
	if !r.known {
		return r.checks
	}
	out := make([]Check, 0, len(r.checks))
	for _, check := range r.checks {
		if k, ok := check.(knownValues); ok {
			if def == nil {
				continue
			}
			check = k.bind(declaredValues(def, r.path))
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

// Diff holds the documents a plan-time decision compares. Prior is nil when the
// resource is being created. Otherwise it is the state body azapi_resource
// last refreshed: configured paths only, so a property the configuration never
// set is absent from Prior. Remote holds the RemotePaths and ForceNew values as
// of the last refresh; it is nil on create and when the plugin declares
// neither.
type Diff struct {
	Prior   map[string]any
	Planned map[string]any
	Remote  map[string]any
}

// priorValue returns the prior value at p: from Prior, else from Remote.
func (d Diff) priorValue(p path) any {
	if v := lookupValue(d.Prior, p); v != nil {
		return v
	}
	return lookupValue(d.Remote, p)
}

func lookupValue(doc map[string]any, p path) any {
	v, _ := p.lookup(doc)
	return v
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
// Retired and CustomizeDiff, in that order. The prior side of ForceNew,
// Transitions and Retired reads Remote when Prior lacks the property; ForceNew
// then reads Rules.Defaults. A ForceNew path triggers when the planned
// document sets it to a value that is not the same as the prior side (see
// same) or is unknown; removing it from the configuration leaves the remote
// value alone and does not.
func (p *Plugin) PlanDiff(d Diff) DiffResult {
	var out DiffResult
	if d.Prior != nil {
		for i, fp := range p.forceNew {
			planned, set := fp.lookup(d.Planned)
			if !set {
				continue
			}
			raw := p.Rules.ForceNew[i]
			prior := d.priorValue(fp)
			if prior == nil {
				prior = jsonValue(p.Rules.Defaults[raw])
			}
			if prior != nil && !IsUnknown(planned) && p.same(raw, planned, prior) {
				continue
			}
			out.Replace = append(out.Replace, Finding{
				Path:    raw,
				Message: "cannot be changed in place, so the resource must be replaced",
			})
		}
	}
	out.Findings = append(out.Findings, checkRequirements(d, p.Rules.Requirements, p.fallback(d.Remote, d.Prior))...)
	for _, t := range p.transitions {
		t.check(p, d, &out)
	}
	today := time.Now().UTC().Format(time.DateOnly)
	for _, r := range p.retired {
		r.check(d, today, &out)
	}
	if p.Rules.CustomizeDiff != nil {
		out.add(p.Rules.CustomizeDiff(d))
	}
	return out
}

// same reports whether a planned and a prior value at a flat ARM path are the
// same value: equal (strings ignoring case), or equivalent per
// Rules.Equivalent.
func (p *Plugin) same(at string, planned, prior any) bool {
	return equalValue(planned, prior) || p.Equivalent(at, planned, prior)
}

// fallback returns the value a condition reads for a property the document
// omits: the remote value, else the prior value, else Rules.Defaults.
func (p *Plugin) fallback(remote, prior map[string]any) func(at path, raw string) any {
	return func(at path, raw string) any {
		for _, doc := range []map[string]any{remote, prior} {
			if v := lookupValue(doc, at); v != nil && !IsUnknown(v) {
				return v
			}
		}
		return jsonValue(p.Rules.Defaults[raw])
	}
}

// Put is the request azapi_resource is about to send.
type Put struct {
	// Body is the request body, edited in place.
	Body map[string]any
	// Update is true when the request updates an existing resource.
	Update bool
	// Remote is the resource as Azure returns it before an update when
	// PutNeedsRemote reports true; nil otherwise.
	Remote map[string]any
}

// PutNeedsRemote reports whether PreparePut reads Put.Remote on update.
func (p *Plugin) PutNeedsRemote() bool {
	return len(p.keepRemote) != 0 || len(p.putDefaults) != 0 || len(p.strip) != 0 || p.Rules.BeforePut != nil
}

// PreparePut shapes the request body: on update KeepRemote and CreateOnly,
// then PutDefaults, Strip and BeforePut.
func (p *Plugin) PreparePut(put *Put) {
	if put.Remote != nil {
		for _, kp := range p.keepRemote {
			obj, key, ok := kp.parent(put.Body, false)
			if !ok || obj[key] != nil {
				continue
			}
			if v := lookupValue(put.Remote, kp); v != nil {
				obj[key] = v
			}
		}
	}
	if put.Update {
		for _, c := range p.createOnly {
			c.delete(put.Body)
		}
	}
	s := scope{doc: put.Body, fallback: p.fallback(put.Remote, nil)}
	for _, d := range p.putDefaults {
		if lookupValue(put.Body, d.path) != nil {
			continue
		}
		if holds, known := d.When.holds(s); !known || !holds {
			continue
		}
		v := lookupValue(put.Remote, d.path)
		if v == nil {
			v = d.Value
		}
		d.path.set(put.Body, v)
	}
	for _, strip := range p.strip {
		if holds, known := strip.When.holds(s); known && holds {
			strip.path.delete(put.Body)
		}
	}
	if p.Rules.BeforePut != nil {
		p.Rules.BeforePut(put)
	}
}

// PutDefault sends a property the API requires in every request when the
// request omits it (absent or null) and When holds for the request: the
// remote value on update, so an existing resource keeps its setting, else
// Value. Missing objects on the way are created. An empty When always holds.
type PutDefault struct {
	Path  string
	Value any
	When  Condition
}

// StripRule deletes Path from the request body when When holds for it.
type StripRule struct {
	Path string
	When Condition
}

// RemoteDocument returns the RemotePaths and ForceNew values of remote, the
// resource as GET returns it, for azapi_resource to keep until the next plan.
// It returns nil when the plugin declares neither.
func (p *Plugin) RemoteDocument(remote any) map[string]any {
	if len(p.remote) == 0 {
		return nil
	}
	body, _ := remote.(map[string]any)
	out := map[string]any{}
	for _, rp := range p.remote {
		if v := lookupValue(body, rp); v != nil {
			rp.set(out, v)
		}
	}
	return out
}

// Equivalent reports whether a configured value and the remote value at an
// ARM path are the same value written differently, per Rules.Equivalent. The
// path has no array markers: array elements share the array's path, as in
// utils.UpdateJsonOption.
func (p *Plugin) Equivalent(at string, config, remote any) bool {
	eq, ok := p.equivalent[at]
	return ok && eq(config, remote)
}

// ListKeys returns Rules.ListKeys keyed by paths without array markers, the
// form list_unique_id_property takes. Callers must not modify it.
func (p *Plugin) ListKeys() map[string]string {
	return p.listKeys
}
