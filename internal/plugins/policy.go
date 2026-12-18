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
// resource. Resource types are compared ignoring case; Validate rejects a
// policy that lists one type twice.
type Policy struct {
	// Enabled turns resource plugins on.
	Enabled bool
	// Enforced lists the resource types whose Error findings fail the plan
	// for the API versions their plugin is verified with. Findings of other
	// types are warnings, so a provider upgrade that adds or changes rules
	// never fails a plan that passed before unless the type opted in.
	Enforced []string
	// Allowed lists, per resource type, the effects other than
	// EffectDiagnostics a resource of the type may opt into with ModeFull.
	Allowed map[string][]Effect
	// Disabled lists, per resource type, the IDs of rules that never run.
	Disabled map[string][]string
}

// lookupFold returns the value of key in m, compared ignoring case. An exact
// match wins, so the result is deterministic even for a policy Validate
// rejects.
func lookupFold[V any](m map[string]V, key string) (V, bool) {
	if v, ok := m[key]; ok {
		return v, true
	}
	for _, k := range sortedKeys(m) {
		if strings.EqualFold(k, key) {
			return m[k], true
		}
	}
	var zero V
	return zero, false
}

// Enforces reports whether Error findings of resourceType fail the plan when
// its plugin is verified.
func (pol Policy) Enforces(resourceType string) bool {
	return slices.ContainsFunc(pol.Enforced, func(t string) bool { return strings.EqualFold(t, resourceType) })
}

// Allows reports whether the policy lets resources of resourceType opt into e.
func (pol Policy) Allows(resourceType string, e Effect) bool {
	if e == EffectDiagnostics {
		return true
	}
	effects, _ := lookupFold(pol.Allowed, resourceType)
	return slices.Contains(effects, e)
}

// Validate checks the policy against r. Errors are entries that are wrong for
// every provider release: a type listed twice (ignoring case), an effect that
// is not one of Effects, and a disabled rule ID no plugin of a covered type
// has, which would leave the rule the entry meant to disable running.
// Warnings are types no plugin covers: such an entry grants and disables
// nothing, and a shared configuration may name a type a later or earlier
// provider release covers.
func (pol Policy) Validate(r *Registry) (warnings []string, errs []error) {
	unknown := func(attribute, t string) {
		if !r.HasType(t) {
			warnings = append(warnings, fmt.Sprintf("%s: no resource plugin of this provider covers %q, so the entry has no effect", attribute, t))
		}
	}
	errs = append(errs, duplicates("enforced_types", pol.Enforced)...)
	for _, t := range pol.Enforced {
		unknown("enforced_types", t)
	}
	errs = append(errs, duplicates("allowed_effects", sortedKeys(pol.Allowed))...)
	for _, t := range sortedKeys(pol.Allowed) {
		unknown("allowed_effects", t)
		for _, e := range pol.Allowed[t] {
			if !slices.Contains(Effects, e) {
				errs = append(errs, fmt.Errorf("allowed_effects for %q: effect %q is not one of %v", t, e, Effects))
			}
		}
	}
	errs = append(errs, duplicates("disabled_rules", sortedKeys(pol.Disabled))...)
	for _, t := range sortedKeys(pol.Disabled) {
		if !r.HasType(t) {
			unknown("disabled_rules", t)
			continue
		}
		for _, id := range pol.Disabled[t] {
			if !r.HasRule(t, id) {
				errs = append(errs, fmt.Errorf("disabled_rules for %q: no rule has ID %q", t, id))
			}
		}
	}
	return warnings, errs
}

// duplicates reports the types listed more than once in types, ignoring case.
func duplicates(attribute string, types []string) []error {
	var errs []error
	seen := map[string]string{}
	for _, t := range types {
		key := strings.ToLower(t)
		if first, ok := seen[key]; ok {
			errs = append(errs, fmt.Errorf("%s: %q and %q name the same resource type", attribute, first, t))
			continue
		}
		seen[key] = t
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
	enforced   bool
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
	a.enforced = a.verified && pol.Enforces(p.Type)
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
			reason = fmt.Sprintf("the plugin is verified with API versions %s only, and this resource uses %s", strings.Join(p.VerifiedVersions, ", "), apiVersion)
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

// Enforced reports whether Error findings are errors: the plugin is verified
// with the resource's API version and the policy lists the type in Enforced.
// Otherwise they are warnings.
func (a *Active) Enforced() bool {
	return a.enforced
}

// Verified reports whether the plugin is verified with the resource's API
// version.
func (a *Active) Verified() bool {
	return a.verified
}

// skip reports whether the rule with id does not run.
func (a *Active) skip(id string) bool {
	if slices.Contains(a.disabled, id) {
		return true
	}
	for _, info := range a.plugin.infos {
		if info.ID == id {
			// An equivalence also decides whether a value changed for
			// ForceNew, Transitions and request rules, which do not depend
			// on drift running: only disabled_rules turns it off there.
			// Equivalent and HasEquivalent check EffectDrift themselves.
			return info.Kind != KindEquivalent && !a.effects[info.Effect]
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

// PlanDiff is Plugin.PlanDiff for the rules that run: replacement rules only
// when EffectReplace runs, and equivalences only when their drift rule runs.
func (a *Active) PlanDiff(d Diff) DiffResult {
	return a.plugin.planDiff(d, a.skip)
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
	return a.plugin.OwnedPaths(body, a.skip)
}

// Equivalent is Plugin.Equivalent for the drift rules that run.
func (a *Active) Equivalent(at string, config, remote any) bool {
	if !a.effects[EffectDrift] {
		return false
	}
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
