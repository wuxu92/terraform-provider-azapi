package plugins

import (
	"fmt"
	"slices"
	"strings"

	aztypes "github.com/Azure/terraform-provider-azapi/internal/azure/types"
)

// Mode is the resource_plugin setting of one azapi_resource.
type Mode string

const (
	// ModeInherit, the default, runs the diagnostics rules only.
	ModeInherit Mode = "inherit"
	// ModeOff runs no rule.
	ModeOff Mode = "off"
	// ModeFull also runs the replacement, request and drift rules the
	// provider policy allows for the type.
	ModeFull Mode = "full"
)

// Modes lists the valid Mode values.
var Modes = []Mode{ModeInherit, ModeOff, ModeFull}

// Policy is the provider's resource_plugins setting: the ceiling for every
// resource. Maps are keyed by ARM resource type, compared ignoring case.
type Policy struct {
	// Enabled turns resource plugins on.
	Enabled bool
	// Allowed lists, per resource type, the effects other than
	// EffectDiagnostics a resource of the type may opt into with ModeFull.
	Allowed map[string][]Effect
	// Disabled lists, per resource type, the IDs of rules that never run.
	Disabled map[string][]string
}

func lookupFold[V any](m map[string]V, key string) (V, bool) {
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return v, true
		}
	}
	var zero V
	return zero, false
}

// Allows reports whether the policy lets resources of resourceType opt into e.
func (pol Policy) Allows(resourceType string, e Effect) bool {
	if e == EffectDiagnostics {
		return true
	}
	effects, _ := lookupFold(pol.Allowed, resourceType)
	return slices.Contains(effects, e)
}

// Validate reports policy entries that name no plugin type or rule in r, and
// effects that are not valid.
func (pol Policy) Validate(r *Registry) []error {
	var errs []error
	for _, t := range sortedKeys(pol.Allowed) {
		if !r.HasType(t) {
			errs = append(errs, fmt.Errorf("allowed_effects: no resource plugin covers %q", t))
		}
		for _, e := range pol.Allowed[t] {
			if !slices.Contains(Effects, e) {
				errs = append(errs, fmt.Errorf("allowed_effects for %q: effect %q is not one of %v", t, e, Effects))
			}
		}
	}
	for _, t := range sortedKeys(pol.Disabled) {
		if !r.HasType(t) {
			errs = append(errs, fmt.Errorf("disabled_rules: no resource plugin covers %q", t))
			continue
		}
		for _, id := range pol.Disabled[t] {
			if !r.HasRule(t, id) {
				errs = append(errs, fmt.Errorf("disabled_rules for %q: no rule has ID %q", t, id))
			}
		}
	}
	return errs
}

// Active is a plugin as it applies to one resource: the rules the policy, the
// resource's Mode and the plugin's verification let run. Its methods mirror
// those of Plugin, leaving out the rules that do not run.
type Active struct {
	plugin     *Plugin
	apiVersion string
	effects    map[Effect]bool
	disabled   []string
	denied     []Finding
	verified   bool
}

// Activate returns the rules of p that run for a resource of API version
// apiVersion under pol and mode, or nil when none runs: p is nil, plugins are
// off, or mode is ModeOff. Diagnostics always run. Replacement, request and
// drift rules run when mode is ModeFull, pol allows their effect for the type,
// and p is verified with apiVersion; Denied reports a requested effect that
// does not run.
func Activate(p *Plugin, apiVersion string, pol Policy, mode Mode) *Active {
	if p == nil || !pol.Enabled || mode == ModeOff {
		return nil
	}
	a := &Active{plugin: p, apiVersion: apiVersion, effects: map[Effect]bool{EffectDiagnostics: true}, verified: p.Verified(apiVersion)}
	a.disabled, _ = lookupFold(pol.Disabled, p.Type)
	if mode != ModeFull {
		return a
	}
	for _, e := range Effects {
		ids := a.ruleIDs(e)
		if len(ids) == 0 {
			continue
		}
		var reason string
		switch {
		case !pol.Allows(p.Type, e):
			reason = fmt.Sprintf("the provider's resource_plugins.allowed_effects does not allow %q for %s", e, p.Type)
		case !a.verified && p.Enforce:
			reason = fmt.Sprintf("the plugin is verified through API version %s only, and this resource uses %s", p.VerifiedThrough, apiVersion)
		case !a.verified:
			reason = "the plugin is advisory: its rules are not verified against the API"
		default:
			a.effects[e] = true
			continue
		}
		a.denied = append(a.denied, Finding{Path: "resource_plugin", Severity: Warning,
			Message: fmt.Sprintf("is %q, but the %s rules (%s) do not run: %s", ModeFull, e, strings.Join(ids, ", "), reason)})
	}
	return a
}

// ruleIDs returns the IDs of the rules of a with effect e that are not
// disabled.
func (a *Active) ruleIDs(e Effect) []string {
	var out []string
	for _, info := range a.plugin.infos {
		if info.Effect == e && !slices.Contains(a.disabled, info.ID) {
			out = append(out, info.ID)
		}
	}
	return out
}

// Plugin returns the plugin a runs.
func (a *Active) Plugin() *Plugin {
	return a.plugin
}

// Runs reports whether effect e runs.
func (a *Active) Runs(e Effect) bool {
	return a.effects[e]
}

// Denied returns warnings for the effects the resource selected with ModeFull
// that do not run, naming the rules that do not run.
func (a *Active) Denied() []Finding {
	return a.denied
}

// Enforced reports whether Error findings are errors: the plugin is enforced
// and verified with the resource's API version. Otherwise they are warnings.
func (a *Active) Enforced() bool {
	return a.verified
}

// skip reports whether the rule with id does not run.
func (a *Active) skip(id string) bool {
	if slices.Contains(a.disabled, id) {
		return true
	}
	for _, info := range a.plugin.infos {
		if info.ID == id {
			return !a.effects[info.Effect]
		}
	}
	return false
}

func (a *Active) filter(findings []Finding) []Finding {
	return slices.DeleteFunc(findings, func(f Finding) bool { return slices.Contains(a.disabled, f.Rule) })
}

// Unsupported returns the Unsupported finding of the plugin, or nil.
func (a *Active) Unsupported() []Finding {
	if a.plugin.Rules.Unsupported == "" {
		return nil
	}
	return a.filter([]Finding{{Rule: "unsupported", Path: "type", Message: a.plugin.Rules.Unsupported}})
}

// Validate is Plugin.Validate without disabled rules.
func (a *Active) Validate(doc map[string]any, def *aztypes.ResourceType) []Finding {
	return a.filter(a.plugin.Validate(doc, def))
}

// PlanDiff is Plugin.PlanDiff without disabled rules, and without
// replacements unless EffectReplace runs.
func (a *Active) PlanDiff(d Diff) DiffResult {
	out := a.plugin.PlanDiff(d)
	out.Findings = a.filter(out.Findings)
	if !a.effects[EffectReplace] {
		out.Replace = nil
	}
	out.Replace = a.filter(out.Replace)
	return out
}

// PutNeedsRemote is Plugin.PutNeedsRemote for the request rules that run.
func (a *Active) PutNeedsRemote(body map[string]any, owned []string) bool {
	return a.effects[EffectRequest] && a.plugin.PutNeedsRemote(body, owned, a.skip)
}

// ClearsOnUpdate is Plugin.ClearsOnUpdate for the request rules that run.
func (a *Active) ClearsOnUpdate(body, remote map[string]any, owned []string) bool {
	return a.effects[EffectRequest] && a.plugin.ClearsOnUpdate(body, remote, owned, a.skip)
}

// PreparePut is Plugin.PreparePut for the request rules that run.
func (a *Active) PreparePut(put *Put) []Finding {
	if !a.effects[EffectRequest] {
		return nil
	}
	return a.plugin.PreparePut(put, a.skip)
}

// PlannedEdits is Plugin.PlannedEdits for the request rules that run.
func (a *Active) PlannedEdits(planned map[string]any, update bool, owned []string) []Finding {
	if !a.effects[EffectRequest] {
		return nil
	}
	return a.plugin.PlannedEdits(planned, update, owned, a.skip)
}

// OwnedPaths is Plugin.OwnedPaths, or nil unless EffectRequest runs.
func (a *Active) OwnedPaths(body map[string]any) []string {
	if !a.effects[EffectRequest] {
		return nil
	}
	return a.plugin.OwnedPaths(body)
}

// Equivalent is Plugin.Equivalent for the drift rules that run.
func (a *Active) Equivalent(at string, config, remote any) bool {
	eq, ok := a.plugin.equivalent[at]
	return ok && !a.skip(eq.id) && eq.fn(config, remote)
}

// HasEquivalent reports whether a drift equivalence runs.
func (a *Active) HasEquivalent() bool {
	if !a.effects[EffectDrift] {
		return false
	}
	for _, eq := range a.plugin.equivalent {
		if !a.skip(eq.id) {
			return true
		}
	}
	return false
}

// ListKeys is Plugin.ListKeys for the drift rules that run. The result is
// new; callers may modify it.
func (a *Active) ListKeys() map[string]string {
	out := map[string]string{}
	for key, keys := range a.plugin.listKeys {
		if !a.skip(a.plugin.listKeyIDs[key]) {
			out[key] = keys
		}
	}
	return out
}
