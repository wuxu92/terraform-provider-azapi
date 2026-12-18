package plugins_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

const thingsType = "Microsoft.Test/things"

// policyPlugin is an enforced plugin verified with 2023-01-01 with one rule
// of every effect.
func policyPlugin(t *testing.T) *plugins.Plugin {
	t.Helper()
	return mustRegistry(t, plugins.Plugin{
		Type:             thingsType,
		Versions:         plugins.From("2020-01-01"),
		Enforce:          true,
		VerifiedVersions: []string{"2023-01-01"},
		Rules: plugins.Rules{
			Validate:         map[string][]plugins.Check{"name": {plugins.StringLength(3, 5)}},
			ForceNew:         []string{"properties.zone"},
			PreserveChildren: []plugins.RequestRule{{Path: "properties.policies", Evidence: "e"}},
			Equivalent:       map[string]plugins.Equivalence{"properties.ip": plugins.IgnoreCase},
		},
	}).Lookup(thingsType, "2023-01-01")
}

var (
	zoneChange = plugins.Diff{
		Prior:   props(map[string]any{"zone": "1"}),
		Planned: props(map[string]any{"zone": "2"}),
	}
	allowAll = plugins.Policy{Enabled: true, Enforced: []string{"MICROSOFT.TEST/things"}, Allowed: map[string][]plugins.Effect{
		"microsoft.test/THINGS": {plugins.EffectReplace, plugins.EffectRequest, plugins.EffectDrift},
	}}
)

func TestActivateOff(t *testing.T) {
	p := policyPlugin(t)
	if a := plugins.Activate(p, "2023-01-01", allowAll, plugins.ModeOff); a != nil {
		t.Error("ModeOff: Activate returned rules")
	}
	if a := plugins.Activate(p, "2023-01-01", plugins.Policy{}, plugins.ModeFull); a != nil {
		t.Error("disabled policy: Activate returned rules")
	}
	if a := plugins.Activate(nil, "2023-01-01", allowAll, plugins.ModeFull); a != nil {
		t.Error("no plugin: Activate returned rules")
	}
}

func TestActivateInherit(t *testing.T) {
	a := plugins.Activate(policyPlugin(t), "2023-01-01", allowAll, plugins.ModeInherit)
	if a == nil {
		t.Fatal("Activate = nil")
	}
	if got := a.Validate(map[string]any{"name": "toolong"}, nil); len(got) != 1 {
		t.Errorf("Validate = %+v, want the diagnostics rule to run", got)
	}
	if got := a.PlanDiff(zoneChange).Replace; len(got) != 0 {
		t.Errorf("Replace = %+v, want none", got)
	}
	if got := a.PlannedEdits(props(map[string]any{}), true, nil); len(got) != 0 {
		t.Errorf("PlannedEdits = %+v, want none", got)
	}
	body := props(map[string]any{})
	if a.PutNeedsRemote(body, nil) || len(a.PreparePut(&plugins.Put{Body: body, Update: true, Remote: props(map[string]any{"policies": []any{"p"}})})) != 0 {
		t.Error("request rules ran")
	}
	if a.Equivalent("properties.ip", "A", "a") || a.HasEquivalent() {
		t.Error("drift equivalence ran")
	}
	if len(a.Denied()) != 0 {
		t.Errorf("Denied = %+v, want none", a.Denied())
	}
}

func TestActivateFull(t *testing.T) {
	a := plugins.Activate(policyPlugin(t), "2023-01-01", allowAll, plugins.ModeFull)
	if !a.Enforced() || len(a.Denied()) != 0 {
		t.Errorf("Enforced = %v, Denied = %+v, want enforced and nothing denied", a.Enforced(), a.Denied())
	}
	if got := a.PlanDiff(zoneChange).Replace; len(got) != 1 || got[0].Rule != "force_new:properties.zone" {
		t.Errorf("Replace = %+v, want the zone replacement", got)
	}
	body := props(map[string]any{})
	edits := a.PreparePut(&plugins.Put{Body: body, Update: true, Remote: props(map[string]any{"policies": []any{"p"}})})
	if len(edits) != 1 || !reflect.DeepEqual(body, props(map[string]any{"policies": []any{"p"}})) {
		t.Errorf("PreparePut edits %+v, body %v, want the policies preserved", edits, body)
	}
	if !a.Equivalent("properties.ip", "A", "a") {
		t.Error("drift equivalence did not run")
	}
}

func TestActivateDenied(t *testing.T) {
	p := policyPlugin(t)
	notAllowed := plugins.Policy{Enabled: true, Allowed: map[string][]plugins.Effect{thingsType: {plugins.EffectDrift}}}
	a := plugins.Activate(p, "2023-01-01", notAllowed, plugins.ModeFull)
	if got := a.PlanDiff(zoneChange).Replace; len(got) != 0 {
		t.Errorf("Replace = %+v, want none", got)
	}
	denied := a.Denied()
	if len(denied) != 2 {
		t.Fatalf("Denied = %+v, want the replace and request effects", denied)
	}
	for i, id := range []string{"force_new:properties.zone", "preserve_children:properties.policies"} {
		if denied[i].Severity != plugins.Warning || denied[i].Path != "resource_plugin" || !strings.Contains(denied[i].Message, id) {
			t.Errorf("Denied[%d] = %+v, want a warning naming %s", i, denied[i], id)
		}
	}
	if !a.Equivalent("properties.ip", "A", "a") {
		t.Error("allowed drift equivalence did not run")
	}

	// An API version the plugin is not verified with, older or newer, runs
	// nothing but diagnostics, and its Error findings are warnings.
	for _, version := range []string{"2022-01-01", "2025-01-01"} {
		other := plugins.Activate(p, version, allowAll, plugins.ModeFull)
		if other.Enforced() || other.Verified() {
			t.Errorf("%s: Enforced = %v, Verified = %v, want neither", version, other.Enforced(), other.Verified())
		}
		if len(other.Denied()) != 3 || !strings.Contains(other.Denied()[0].Message, "2023-01-01") {
			t.Errorf("%s: Denied = %+v, want every effect denied naming the verified version", version, other.Denied())
		}
		if got := other.PlanDiff(zoneChange).Replace; len(got) != 0 {
			t.Errorf("%s: Replace = %+v, want none", version, got)
		}
	}
}

// TestActivateNotEnforced checks that a verified plugin's errors are
// warnings unless the policy lists the type in Enforced, while its effects
// still run.
func TestActivateNotEnforced(t *testing.T) {
	pol := allowAll
	pol.Enforced = nil
	a := plugins.Activate(policyPlugin(t), "2023-01-01", pol, plugins.ModeFull)
	if a.Enforced() || !a.Verified() {
		t.Errorf("Enforced = %v, Verified = %v, want verified but not enforced", a.Enforced(), a.Verified())
	}
	if got := a.PlanDiff(zoneChange).Replace; len(got) != 1 {
		t.Errorf("Replace = %+v, want the zone replacement", got)
	}
}

func TestActivateDisabledRule(t *testing.T) {
	pol := allowAll
	pol.Disabled = map[string][]string{thingsType: {"validate:name", "force_new:properties.zone"}}
	a := plugins.Activate(policyPlugin(t), "2023-01-01", pol, plugins.ModeFull)
	if got := a.Validate(map[string]any{"name": "toolong"}, nil); len(got) != 0 {
		t.Errorf("Validate = %+v, want the disabled rule dropped", got)
	}
	if got := a.PlanDiff(zoneChange).Replace; len(got) != 0 {
		t.Errorf("Replace = %+v, want the disabled rule dropped", got)
	}
	if len(a.Denied()) != 0 {
		t.Errorf("Denied = %+v, want none", a.Denied())
	}
}

func TestPolicyValidate(t *testing.T) {
	r := mustRegistry(t, plugins.Plugin{Type: thingsType, Versions: plugins.From("2020-01-01"),
		Rules: plugins.Rules{ForceNew: []string{"properties.zone"}}})
	valid := plugins.Policy{Enabled: true,
		Allowed:  map[string][]plugins.Effect{"microsoft.test/things": {plugins.EffectReplace}},
		Disabled: map[string][]string{thingsType: {"force_new:properties.zone"}},
	}
	if warnings, errs := valid.Validate(r); len(warnings) != 0 || len(errs) != 0 {
		t.Errorf("valid policy: warnings %v, errors %v", warnings, errs)
	}
	// An unknown type only warns, so a configuration stays valid across
	// provider versions that add or remove plugins; a mistake that could
	// leave a rule running or grant the wrong effect is an error.
	cases := map[string]struct {
		pol            plugins.Policy
		warnings, errs int
	}{
		"unknown enforced type": {plugins.Policy{Enforced: []string{"Microsoft.Test/others"}}, 1, 0},
		"unknown allowed type":  {plugins.Policy{Allowed: map[string][]plugins.Effect{"Microsoft.Test/others": {plugins.EffectReplace}}}, 1, 0},
		"unknown disabled type": {plugins.Policy{Disabled: map[string][]string{"Microsoft.Test/others": {"force_new:properties.zone"}}}, 1, 0},
		"unknown effect":        {plugins.Policy{Allowed: map[string][]plugins.Effect{thingsType: {"teleport"}}}, 0, 1},
		"diagnostics effect":    {plugins.Policy{Allowed: map[string][]plugins.Effect{thingsType: {plugins.EffectDiagnostics}}}, 0, 1},
		"unknown rule ID":       {plugins.Policy{Disabled: map[string][]string{thingsType: {"force_new:properties.other"}}}, 0, 1},
		"duplicate enforced":    {plugins.Policy{Enforced: []string{thingsType, "microsoft.test/things"}}, 0, 1},
		"duplicate allowed": {plugins.Policy{Allowed: map[string][]plugins.Effect{
			thingsType: {plugins.EffectReplace}, "microsoft.test/things": {plugins.EffectDrift},
		}}, 0, 1},
		"duplicate disabled": {plugins.Policy{Disabled: map[string][]string{
			thingsType: {"force_new:properties.zone"}, "MICROSOFT.TEST/THINGS": nil,
		}}, 0, 1},
	}
	for name, c := range cases {
		warnings, errs := c.pol.Validate(r)
		if len(warnings) != c.warnings || len(errs) != c.errs {
			t.Errorf("%s: warnings %v, errors %v, want %d and %d", name, warnings, errs, c.warnings, c.errs)
		}
	}
}

// TestPolicyLookupDeterministic checks that a policy listing a type twice in
// different case resolves to the exact match every time.
func TestPolicyLookupDeterministic(t *testing.T) {
	p := policyPlugin(t)
	pol := plugins.Policy{Enabled: true, Disabled: map[string][]string{
		thingsType:              {"force_new:properties.zone"},
		"microsoft.test/THINGS": nil,
		"MICROSOFT.TEST/things": nil,
	}, Allowed: map[string][]plugins.Effect{thingsType: plugins.Effects}}
	for range 50 {
		if got := plugins.Activate(p, "2023-01-01", pol, plugins.ModeFull).PlanDiff(zoneChange).Replace; len(got) != 0 {
			t.Fatalf("Replace = %+v, want the exact-case entry to disable the rule", got)
		}
	}
}

// TestPreviews checks that a plugin covers prerelease API versions only when
// it sets Previews.
func TestPreviews(t *testing.T) {
	for _, previews := range []bool{false, true} {
		r := mustRegistry(t, plugins.Plugin{Type: thingsType, Versions: plugins.From("2020-01-01"), Previews: previews})
		if got := r.Lookup(thingsType, "2021-01-01-preview") != nil; got != previews {
			t.Errorf("Previews=%v: preview covered = %v", previews, got)
		}
		if r.Lookup(thingsType, "2021-01-01") == nil {
			t.Errorf("Previews=%v: stable version not covered", previews)
		}
	}
}
