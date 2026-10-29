package plugins

import (
	"errors"
	"reflect"
	"time"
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
// document.
func (p *Plugin) Validate(doc map[string]any) []Finding {
	var out []Finding
	for _, rule := range p.validate {
		rule.path.visit(doc, func(at string, v any) {
			if v == nil || IsUnknown(v) {
				return
			}
			for _, check := range rule.checks {
				if err := check.Check(v); err != nil {
					out = append(out, Finding{Path: at, Message: err.Error(), Severity: rule.severity})
				}
			}
		})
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
// set is absent from Prior. Remote holds the RemotePaths values as of the last
// refresh; it is nil on create and when the plugin declares no RemotePaths.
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

// PlanDiff applies ForceNew, Requirements, Transitions (ordered by path),
// Retired and CustomizeDiff, in that order. The prior side of ForceNew,
// Transitions and Retired reads Remote when Prior lacks the property. A
// ForceNew path triggers when the planned document sets it to a value that
// differs from the prior side or is unknown; removing it from the
// configuration leaves the remote value alone and does not.
func (p *Plugin) PlanDiff(d Diff) DiffResult {
	var out DiffResult
	if d.Prior != nil {
		for i, fp := range p.forceNew {
			planned, set := fp.lookup(d.Planned)
			if !set {
				continue
			}
			if prior := d.priorValue(fp); prior != nil && !IsUnknown(planned) && reflect.DeepEqual(prior, planned) {
				continue
			}
			out.Replace = append(out.Replace, Finding{
				Path:    p.Rules.ForceNew[i],
				Message: "cannot be changed in place, so the resource must be replaced",
			})
		}
	}
	out.Findings = append(out.Findings, checkRequirements(d, p.Rules.Requirements, p.fallback(d.Remote, d.Prior))...)
	for _, t := range p.transitions {
		t.check(d, &out)
	}
	today := time.Now().UTC().Format(time.DateOnly)
	for _, r := range p.retired {
		r.check(d, today, &out)
	}
	if p.Rules.CustomizeDiff != nil {
		custom := p.Rules.CustomizeDiff(d)
		out.Replace = append(out.Replace, custom.Replace...)
		out.Findings = append(out.Findings, custom.Findings...)
	}
	return out
}

// fallback returns the value a condition reads for a property the document
// omits: the remote value, else the prior value, else Rules.Defaults.
func (p *Plugin) fallback(remote, prior map[string]any) func(raw string) any {
	return func(raw string) any {
		for _, doc := range []map[string]any{remote, prior} {
			if v, _ := Value(doc, raw); v != nil && !IsUnknown(v) {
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
	// Remote is the resource as Azure returns it before an update; nil on
	// create.
	Remote map[string]any
}

// PutNeedsRemote reports whether PreparePut reads Put.Remote on update.
func (p *Plugin) PutNeedsRemote() bool {
	return len(p.Rules.KeepRemote) != 0 || p.Rules.BeforePut != nil
}

// PreparePut shapes the request body: on update KeepRemote, then PutDefaults,
// Strip and BeforePut.
func (p *Plugin) PreparePut(put *Put) {
	if put.Remote != nil {
		for _, raw := range p.Rules.KeepRemote {
			obj, key, ok := parent(put.Body, raw, false)
			if !ok || obj[key] != nil {
				continue
			}
			if v, _ := Value(put.Remote, raw); v != nil {
				obj[key] = v
			}
		}
	}
	for _, raw := range sortedKeys(p.Rules.PutDefaults) {
		SetIfAbsent(put.Body, raw, p.Rules.PutDefaults[raw])
	}
	s := scope{doc: put.Body, fallback: p.fallback(put.Remote, nil)}
	for _, strip := range p.Rules.Strip {
		if holds, known := strip.When.holds(s); known && holds {
			Delete(put.Body, strip.Path)
		}
	}
	if p.Rules.BeforePut != nil {
		p.Rules.BeforePut(put)
	}
}

// StripRule deletes Path from the request body when When holds for it.
type StripRule struct {
	Path string
	When Condition
}

// RemoteDocument returns the RemotePaths values of remote, the resource as GET
// returns it, for azapi_resource to keep until the next plan. It returns nil
// when the plugin declares no RemotePaths.
func (p *Plugin) RemoteDocument(remote any) map[string]any {
	if len(p.Rules.RemotePaths) == 0 {
		return nil
	}
	body, _ := remote.(map[string]any)
	out := map[string]any{}
	for _, raw := range p.Rules.RemotePaths {
		if v, _ := Value(body, raw); v != nil {
			Set(out, raw, v)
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
