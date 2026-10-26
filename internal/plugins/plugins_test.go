package plugins_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/azure"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

func mustRegistry(t *testing.T, ps ...plugins.Plugin) *plugins.Registry {
	t.Helper()
	r, err := plugins.NewRegistry(ps...)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return r
}

func TestRegistryLookup(t *testing.T) {
	r := mustRegistry(t,
		plugins.Plugin{Type: "Microsoft.Test/things", Versions: plugins.VersionRange{From: "2020-01-01", Until: "2023-01-01"}},
		plugins.Plugin{Type: "Microsoft.Test/things", Versions: plugins.From("2023-01-01")},
	)
	cases := []struct {
		resourceType, version string
		wantFrom              string // "" means no plugin
	}{
		{"Microsoft.Test/things", "2019-12-31", ""},
		{"Microsoft.Test/things", "2020-01-01", "2020-01-01"},
		{"microsoft.test/THINGS", "2021-06-01", "2020-01-01"},
		{"Microsoft.Test/things", "2022-12-01-preview", "2020-01-01"},
		{"Microsoft.Test/things", "2023-01-01-preview", "2023-01-01"},
		{"Microsoft.Test/things", "2023-01-01", "2023-01-01"},
		{"Microsoft.Test/things", "2099-01-01", "2023-01-01"},
		{"Microsoft.Test/things", "not-a-version", ""},
		{"Microsoft.Test/others", "2021-06-01", ""},
	}
	for _, c := range cases {
		p := r.Lookup(c.resourceType, c.version)
		got := ""
		if p != nil {
			got = p.Versions.From
		}
		if got != c.wantFrom {
			t.Errorf("Lookup(%q, %q) = range from %q, want %q", c.resourceType, c.version, got, c.wantFrom)
		}
	}
}

func TestNewRegistryRejects(t *testing.T) {
	withRules := func(rules plugins.Rules) []plugins.Plugin {
		return []plugins.Plugin{{Type: "Microsoft.Test/things", Versions: plugins.From("2020-01-01"), Rules: rules}}
	}
	cases := map[string][]plugins.Plugin{
		"overlapping ranges": {
			{Type: "Microsoft.Test/things", Versions: plugins.VersionRange{From: "2020-01-01", Until: "2023-01-01"}},
			{Type: "microsoft.test/things", Versions: plugins.From("2022-06-01")},
		},
		"empty range":         {{Type: "Microsoft.Test/things", Versions: plugins.VersionRange{From: "2023-01-01", Until: "2023-01-01"}}},
		"missing From":        {{Type: "Microsoft.Test/things"}},
		"array in ForceNew":   withRules(plugins.Rules{ForceNew: []string{"properties.items[].name"}}),
		"malformed path":      withRules(plugins.Rules{ForceNew: []string{"properties..name"}}),
		"rule without checks": withRules(plugins.Rules{Validate: map[string][]plugins.Check{"name": nil}}),
		"requirement without Then": withRules(plugins.Rules{Requirements: []plugins.Requirement{
			{Path: "properties.a", When: plugins.Present("properties.a"), Message: "m"},
		}}),
		"array in condition path": withRules(plugins.Rules{Requirements: []plugins.Requirement{
			{Path: "properties.a", When: plugins.Equal("properties.items[].a", "x"), Then: plugins.Present("properties.b"), Message: "m"},
		}}),
		"transition without outcome": withRules(plugins.Rules{Transitions: map[string][]plugins.Transition{
			"properties.state": {{From: plugins.Is("Locked"), Message: "m"}},
		}}),
		"replace without message": withRules(plugins.Rules{Transitions: map[string][]plugins.Transition{
			"properties.state": {{Outcome: plugins.Replace}},
		}}),
		"array in transitions path": withRules(plugins.Rules{Transitions: map[string][]plugins.Transition{
			"properties.items[].state": {{Outcome: plugins.Allow}},
		}}),
	}
	for name, ps := range cases {
		if _, err := plugins.NewRegistry(ps...); err == nil {
			t.Errorf("%s: NewRegistry succeeded, want error", name)
		}
	}
}

func TestValidate(t *testing.T) {
	r := mustRegistry(t, plugins.Plugin{
		Type:     "Microsoft.Test/things",
		Versions: plugins.From("2020-01-01"),
		Rules: plugins.Rules{Validate: map[string][]plugins.Check{
			"name":                     {plugins.StringLength(3, 5)},
			"properties.rules[].cidr":  {plugins.IPv4OrCIDR},
			"properties.tags[]":        {plugins.OneOfIgnoreCase("Red", "Blue")},
			"properties.retentionDays": {plugins.IntBetween(7, 90)},
		}},
	})
	p := r.Lookup("Microsoft.Test/things", "2024-01-01")

	doc := map[string]any{
		"name": "toolongname",
		"properties": map[string]any{
			"rules": []any{
				map[string]any{"cidr": "10.0.0.0/24"},
				map[string]any{"cidr": "2001:db8::/32"},
				map[string]any{"cidr": plugins.Unknown},
				map[string]any{"cidr": nil},
			},
			"tags":          []any{"red", "BLUE", "green", plugins.Unknown},
			"retentionDays": 7.5,
		},
	}
	var got []string
	for _, f := range p.Validate(doc) {
		got = append(got, f.Path)
	}
	want := []string{"name", "properties.retentionDays", "properties.rules[1].cidr", "properties.tags[2]"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("finding paths = %v, want %v", got, want)
	}

	if findings := p.Validate(map[string]any{"name": plugins.Unknown, "properties": plugins.Unknown}); len(findings) != 0 {
		t.Errorf("unknown values produced findings: %v", findings)
	}
}

func TestChecks(t *testing.T) {
	cases := []struct {
		name  string
		check plugins.Check
		value any
		ok    bool
	}{
		{"ipv4", plugins.IPv4OrCIDR, "10.1.2.3", true},
		{"ipv4 cidr", plugins.IPv4OrCIDR, "10.1.2.0/24", true},
		{"ipv4 cidr with host bits", plugins.IPv4OrCIDR, "10.1.2.3/24", true},
		{"ipv6", plugins.IPv4OrCIDR, "2001:db8::1", false},
		{"bad prefix", plugins.IPv4OrCIDR, "10.1.2.0/33", false},
		{"int lower bound", plugins.IntBetween(7, 90), 7.0, true},
		{"int upper bound", plugins.IntBetween(7, 90), 90.0, true},
		{"int below", plugins.IntBetween(7, 90), 6.0, false},
		{"int fraction", plugins.IntBetween(7, 90), 30.5, false},
		{"int as string", plugins.IntBetween(7, 90), "30", false},
		{"uuid upper", plugins.UUID, "6F1D0B8C-1A2B-4C3D-8E9F-001122334455", true},
		{"uuid short", plugins.UUID, "6f1d0b8c-1a2b-4c3d-8e9f-00112233445", false},
		{"one of case", plugins.OneOfIgnoreCase("GetRotationPolicy"), "getrotationpolicy", true},
		{"one of miss", plugins.OneOfIgnoreCase("Get"), "Got", false},
		{"length counts runes", plugins.StringLength(1, 2), "éé", true},
	}
	for _, c := range cases {
		if err := c.check.Check(c.value); (err == nil) != c.ok {
			t.Errorf("%s: Check(%v) error = %v, want ok=%v", c.name, c.value, err, c.ok)
		}
	}
}

func TestPlanDiffForceNew(t *testing.T) {
	r := mustRegistry(t, plugins.Plugin{
		Type:     "Microsoft.Test/things",
		Versions: plugins.From("2020-01-01"),
		Rules:    plugins.Rules{ForceNew: []string{"properties.zone"}},
	})
	p := r.Lookup("Microsoft.Test/things", "2024-01-01")
	zone := func(v any) map[string]any { return map[string]any{"properties": map[string]any{"zone": v}} }
	cases := []struct {
		name           string
		prior, planned map[string]any
		replace        bool
	}{
		{"create", nil, zone("1"), false},
		{"unchanged", zone("1"), zone("1"), false},
		{"changed", zone("1"), zone("2"), true},
		{"unknown", zone("1"), zone(plugins.Unknown), true},
		{"unknown parent", zone("1"), map[string]any{"properties": plugins.Unknown}, true},
		{"newly configured", map[string]any{}, zone("1"), true},
		{"no longer configured", zone("1"), map[string]any{"properties": map[string]any{}}, false},
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Prior: c.prior, Planned: c.planned})
		if (len(got.Replace) != 0) != c.replace {
			t.Errorf("%s: Replace = %v, want replace=%v", c.name, got.Replace, c.replace)
		}
	}
}

func TestConditions(t *testing.T) {
	doc := map[string]any{"kind": "StorageV2", "sku": map[string]any{"name": "Premium_LRS"}, "properties": map[string]any{
		"isHnsEnabled": true, "accessTier": plugins.Unknown, "count": 7.0,
	}}
	cases := []struct {
		name         string
		c            plugins.Condition
		holds, known bool
	}{
		{"Equal string folds case", plugins.Equal("kind", "storagev2"), true, true},
		{"Equal bool", plugins.Equal("properties.isHnsEnabled", false), false, true},
		{"Equal int matches JSON number", plugins.Equal("properties.count", 7), true, true},
		{"Equal absent", plugins.Equal("properties.missing", true), false, false},
		{"Equal unknown", plugins.Equal("properties.accessTier", "Hot"), false, false},
		{"EqualWithDefault absent", plugins.EqualWithDefault("properties.missing", true, true), true, true},
		{"EqualWithDefault unknown", plugins.EqualWithDefault("properties.accessTier", "Hot", "Hot"), false, false},
		{"OneOf", plugins.OneOf("kind", "BlobStorage", "StorageV2"), true, true},
		{"HasPrefix", plugins.HasPrefix("sku.name", "premium_"), true, true},
		{"Present set", plugins.Present("kind"), true, true},
		{"Present absent", plugins.Present("properties.missing"), false, true},
		{"Present unknown", plugins.Present("properties.accessTier"), false, false},
		{"And", plugins.And(plugins.Present("kind"), plugins.Equal("kind", "Storage")), false, true},
		{"And unknown operand", plugins.And(plugins.Equal("kind", "Storage"), plugins.Present("properties.accessTier")), false, false},
		{"Or", plugins.Or(plugins.Equal("kind", "Storage"), plugins.Present("kind")), true, true},
		{"Not", plugins.Not(plugins.Equal("kind", "Storage")), true, true},
	}
	for _, c := range cases {
		if holds, known := c.c.Eval(doc); holds != c.holds || known != c.known {
			t.Errorf("%s = (%v, %v), want (%v, %v)", c.name, holds, known, c.holds, c.known)
		}
	}
}

func TestPlanDiffRequirements(t *testing.T) {
	r := mustRegistry(t, plugins.Plugin{
		Type:     "Microsoft.Test/things",
		Versions: plugins.From("2020-01-01"),
		Rules: plugins.Rules{Requirements: []plugins.Requirement{{
			Path:    "properties.isHnsEnabled",
			When:    plugins.Equal("properties.isHnsEnabled", true),
			Then:    plugins.OneOf("kind", "StorageV2"),
			Message: `cannot be true when kind is "{kind}"`,
		}}},
	})
	p := r.Lookup("Microsoft.Test/things", "2024-01-01")
	doc := func(kind any) map[string]any {
		return map[string]any{"kind": kind, "properties": map[string]any{"isHnsEnabled": true}}
	}
	for _, prior := range []map[string]any{nil, doc("FileStorage")} {
		got := p.PlanDiff(plugins.Diff{Prior: prior, Planned: doc("FileStorage")}).Findings
		if len(got) != 1 || got[0].Path != "properties.isHnsEnabled" || got[0].Message != `cannot be true when kind is "FileStorage"` {
			t.Errorf("prior %v: findings %+v", prior, got)
		}
	}
	for _, kind := range []any{"StorageV2", plugins.Unknown, nil} {
		if got := p.PlanDiff(plugins.Diff{Planned: doc(kind)}); len(got.Findings) != 0 {
			t.Errorf("kind %v: unexpected findings %+v", kind, got.Findings)
		}
	}
}

func TestPlanDiffTransitions(t *testing.T) {
	r := mustRegistry(t, plugins.Plugin{
		Type:     "Microsoft.Test/things",
		Versions: plugins.From("2020-01-01"),
		Rules: plugins.Rules{Transitions: map[string][]plugins.Transition{"properties.state": {
			{To: plugins.IsUnknownValue, Outcome: plugins.Allow},
			{From: plugins.Creating, To: plugins.Is("Locked"), Outcome: plugins.Reject, Message: "cannot start as {to}"},
			{From: plugins.Is("Locked"), Outcome: plugins.Replace, Message: "cannot leave {from} for {to}"},
		}}},
	})
	p := r.Lookup("Microsoft.Test/things", "2024-01-01")
	doc := func(v any) map[string]any { return map[string]any{"properties": map[string]any{"state": v}} }
	cases := []struct {
		name            string
		prior, planned  map[string]any
		reject, replace string
	}{
		{"create rejected", nil, doc("Locked"), "cannot start as Locked", ""},
		{"create allowed", nil, doc("Unlocked"), "", ""},
		{"unchanged ignoring case", doc("Locked"), doc("locked"), "", ""},
		{"replace", doc("Locked"), doc("Unlocked"), "", "cannot leave Locked for Unlocked"},
		{"unknown allowed", doc("Locked"), doc(plugins.Unknown), "", ""},
		{"removed from plan", doc("Locked"), map[string]any{}, "", ""},
		{"no rule matches", doc("Disabled"), doc("Unlocked"), "", ""},
	}
	message := func(fs []plugins.Finding) string {
		if len(fs) == 0 {
			return ""
		}
		return fs[0].Message
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Prior: c.prior, Planned: c.planned})
		if message(got.Findings) != c.reject || message(got.Replace) != c.replace {
			t.Errorf("%s: %+v, want reject %q replace %q", c.name, got, c.reject, c.replace)
		}
	}
}

// TestResolvePlanTimePaths checks that the resolve gate covers the paths of
// transitions, requirements, their conditions and message placeholders.
func TestResolvePlanTimePaths(t *testing.T) {
	def, err := azure.GetResourceDefinition("Microsoft.KeyVault/vaults", "2025-05-01")
	if err != nil || def == nil {
		t.Fatalf("loading definition: %v", err)
	}
	r := mustRegistry(t, plugins.Plugin{
		Type:     "Microsoft.KeyVault/vaults",
		Versions: plugins.From("2019-09-01"),
		Rules: plugins.Rules{
			Requirements: []plugins.Requirement{{
				Path:    "properties.enablePurgeProtection",
				When:    plugins.Equal("properties.enablePurgeProtection", true),
				Then:    plugins.Not(plugins.Equal("properties.enableSoftDelet", false)),
				Message: "cannot be true for a {properties.sku.nam} vault",
			}},
			Transitions: map[string][]plugins.Transition{
				"properties.networkAcls.defaultAction": {{Outcome: plugins.Allow}},
				"properties.publicNetworkAcces":        {{Outcome: plugins.Allow}},
			},
		},
	})
	errs := r.Lookup("Microsoft.KeyVault/vaults", "2025-05-01").Resolve(def)
	var got []string
	for _, err := range errs {
		got = append(got, err.Error())
	}
	for _, typo := range []string{"properties.enableSoftDelet", "properties.sku.nam", "properties.publicNetworkAcces"} {
		if !strings.Contains(strings.Join(got, "\n"), `"`+typo+`"`) {
			t.Errorf("Resolve did not report %q: %v", typo, got)
		}
	}
	if len(got) != 3 {
		t.Errorf("Resolve = %v, want 3 errors", got)
	}
}
