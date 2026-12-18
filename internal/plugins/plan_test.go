package plugins_test

import (
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// planPlugin is policyPlugin with a tier whose downgrade is rejected and
// whose upgrade replaces the resource.
func planPlugin(t *testing.T) *plugins.Plugin {
	t.Helper()
	return mustRegistry(t, plugins.Plugin{
		Type:             thingsType,
		Versions:         plugins.From("2020-01-01"),
		Enforce:          true,
		VerifiedVersions: []string{"2023-01-01"},
		Rules: plugins.Rules{
			Validate: map[string][]plugins.Check{"name": {plugins.StringLength(3, 5)}},
			ForceNew: []string{"properties.zone", "properties.ip"},
			Transitions: map[string][]plugins.Transition{"properties.tier": {
				{From: plugins.Is("Premium"), To: plugins.Is("Basic"), Outcome: plugins.Reject, Message: "cannot be downgraded"},
				{From: plugins.Is("Basic"), To: plugins.Is("Premium"), Outcome: plugins.Replace, Message: "replaces"},
			}},
			Equivalent: map[string]plugins.Equivalence{"properties.ip": plugins.IPv4HostAsCIDR32},
		},
	}).Lookup(thingsType, "2023-01-01")
}

func activePlan(t *testing.T, disabled ...string) *plugins.Active {
	t.Helper()
	pol := allowAll
	if len(disabled) != 0 {
		pol.Disabled = map[string][]string{thingsType: disabled}
	}
	a := plugins.Activate(planPlugin(t), "2023-01-01", pol, plugins.ModeFull)
	if a == nil {
		t.Fatal("Activate = nil")
	}
	return a
}

func rules(fs []plugins.Finding) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Rule
	}
	return out
}

func TestTransitionOutcomesDisabledSeparately(t *testing.T) {
	downgrade := plugins.Diff{Prior: props(map[string]any{"tier": "Premium"}), Planned: props(map[string]any{"tier": "Basic"})}
	upgrade := plugins.Diff{Prior: props(map[string]any{"tier": "Basic"}), Planned: props(map[string]any{"tier": "Premium"})}

	a := activePlan(t, "transition:properties.tier:replace")
	if got := a.PlanDiff(upgrade).Replace; len(got) != 0 {
		t.Errorf("disabled replace outcome: Replace = %v, want none", rules(got))
	}
	if got := a.PlanDiff(downgrade).Findings; len(got) != 1 || got[0].Rule != "transition:properties.tier" {
		t.Errorf("Reject outcome with the replace outcome disabled: Findings = %v", rules(got))
	}

	a = activePlan(t, "transition:properties.tier")
	if got := a.PlanDiff(downgrade).Findings; len(got) != 0 {
		t.Errorf("disabled reject outcome: Findings = %v, want none", rules(got))
	}
	if got := a.PlanDiff(upgrade).Replace; len(got) != 1 || got[0].Rule != "transition:properties.tier:replace" {
		t.Errorf("Replace outcome with the reject outcome disabled: Replace = %v", rules(got))
	}
}

func TestForceNewHonorsDisabledEquivalence(t *testing.T) {
	d := plugins.Diff{Prior: props(map[string]any{"ip": "1.2.3.4"}), Planned: props(map[string]any{"ip": "1.2.3.4/32"})}
	if got := activePlan(t).PlanDiff(d).Replace; len(got) != 0 {
		t.Errorf("equivalent values: Replace = %v, want none", rules(got))
	}
	if got := activePlan(t, "equivalent:properties.ip").PlanDiff(d).Replace; len(got) != 1 {
		t.Errorf("equivalence disabled: Replace = %v, want force_new:properties.ip", rules(got))
	}
	// Drift not running leaves the equivalence deciding the same value.
	pol := plugins.Policy{Enabled: true, Allowed: map[string][]plugins.Effect{thingsType: {plugins.EffectReplace}}}
	a := plugins.Activate(planPlugin(t), "2023-01-01", pol, plugins.ModeFull)
	if got := a.PlanDiff(d).Replace; len(got) != 0 {
		t.Errorf("drift not allowed: Replace = %v, want none", rules(got))
	}
	if a.Equivalent("properties.ip", "1.2.3.4", "1.2.3.4/32") {
		t.Error("drift not allowed: Equivalent = true")
	}
}

func TestPlanDiffIgnoredUnderUnknownParent(t *testing.T) {
	d := plugins.Diff{Prior: props(map[string]any{"zone": "1"}), Planned: map[string]any{"properties": plugins.Unknown}}
	if got := activePlan(t).PlanDiff(d).Replace; len(got) != 1 {
		t.Fatalf("control: Replace = %v, want the unknown zone to replace", rules(got))
	}
	d.Ignored = []string{"properties.zone"}
	if got := activePlan(t).PlanDiff(d).Replace; len(got) != 0 {
		t.Errorf("ignored: Replace = %v, want none", rules(got))
	}
}

func TestPlanDiffPresenceOnlyNeverReplaces(t *testing.T) {
	// Azure has an object at zone, kept by RemoteDocument as an empty
	// object: the plan cannot tell whether the planned value differs.
	d := plugins.Diff{
		Prior:   props(map[string]any{}),
		Planned: props(map[string]any{"zone": map[string]any{"name": "2"}}),
		Remote:  planPlugin(t).RemoteDocument(props(map[string]any{"zone": map[string]any{"name": "1"}})),
	}
	if got := activePlan(t).PlanDiff(d).Replace; len(got) != 0 {
		t.Errorf("Replace = %v, want none", rules(got))
	}
}

func TestPlanWithoutRequest(t *testing.T) {
	// Replace is not allowed, so the ForceNew rule is denied under full.
	pol := plugins.Policy{Enabled: true, Enforced: []string{thingsType}, Allowed: map[string][]plugins.Effect{thingsType: {plugins.EffectRequest}}}
	a := plugins.Activate(planPlugin(t), "2023-01-01", pol, plugins.ModeFull)
	in := plugins.PlanInput{
		Prior:    map[string]any{"name": "abc", "properties": map[string]any{"zone": "1"}},
		Planned:  map[string]any{"name": "toolong", "properties": map[string]any{"zone": "2"}},
		Validate: true,
	}
	out := a.Plan(in)
	if len(out.Findings) != len(a.Denied()) || len(out.Replace) != 0 || len(out.Edits) != 0 {
		t.Errorf("no request: Plan = %+v, want only the Denied findings %+v", out, a.Denied())
	}
	in.Sends = true
	if out := a.Plan(in); len(out.Findings) <= len(a.Denied()) {
		t.Errorf("request: Findings = %v, want the Validate finding too", rules(out.Findings))
	}
}
