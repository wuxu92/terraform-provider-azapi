package plugins_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

const thingsType = "Microsoft.Test/things"

// policyPlugin is an enforced plugin verified through 2024-01-01 with one rule
// of every effect.
func policyPlugin(t *testing.T) *plugins.Plugin {
	t.Helper()
	return mustRegistry(t, plugins.Plugin{
		Type:            thingsType,
		Versions:        plugins.From("2020-01-01"),
		Enforce:         true,
		VerifiedThrough: "2024-01-01",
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
	allowAll = plugins.Policy{Enabled: true, Allowed: map[string][]plugins.Effect{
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

	// A newer API version than VerifiedThrough runs nothing but diagnostics,
	// and its Error findings are warnings.
	newer := plugins.Activate(p, "2025-01-01", allowAll, plugins.ModeFull)
	if newer.Enforced() {
		t.Error("newer version: Enforced = true")
	}
	if len(newer.Denied()) != 3 || !strings.Contains(newer.Denied()[0].Message, "2024-01-01") {
		t.Errorf("newer version: Denied = %+v, want every effect denied naming VerifiedThrough", newer.Denied())
	}
	if got := newer.PlanDiff(zoneChange).Replace; len(got) != 0 {
		t.Errorf("newer version: Replace = %+v, want none", got)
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
	if errs := valid.Validate(r); len(errs) != 0 {
		t.Errorf("valid policy: %v", errs)
	}
	cases := map[string]plugins.Policy{
		"unknown allowed type":  {Allowed: map[string][]plugins.Effect{"Microsoft.Test/others": {plugins.EffectReplace}}},
		"unknown effect":        {Allowed: map[string][]plugins.Effect{thingsType: {"teleport"}}},
		"diagnostics effect":    {Allowed: map[string][]plugins.Effect{thingsType: {plugins.EffectDiagnostics}}},
		"unknown disabled type": {Disabled: map[string][]string{"Microsoft.Test/others": {"force_new:properties.zone"}}},
		"unknown rule ID":       {Disabled: map[string][]string{thingsType: {"force_new:properties.other"}}},
	}
	for name, pol := range cases {
		if errs := pol.Validate(r); len(errs) != 1 {
			t.Errorf("%s: errors %v, want one", name, errs)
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
