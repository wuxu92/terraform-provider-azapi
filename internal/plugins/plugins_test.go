package plugins_test

import (
	"reflect"
	"testing"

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
	cases := map[string][]plugins.Plugin{
		"overlapping ranges": {
			{Type: "Microsoft.Test/things", Versions: plugins.VersionRange{From: "2020-01-01", Until: "2023-01-01"}},
			{Type: "microsoft.test/things", Versions: plugins.From("2022-06-01")},
		},
		"empty range":         {{Type: "Microsoft.Test/things", Versions: plugins.VersionRange{From: "2023-01-01", Until: "2023-01-01"}}},
		"missing From":        {{Type: "Microsoft.Test/things"}},
		"array in ForceNew":   {{Type: "Microsoft.Test/things", Versions: plugins.From("2020-01-01"), Rules: plugins.Rules{ForceNew: []string{"properties.items[].name"}}}},
		"malformed path":      {{Type: "Microsoft.Test/things", Versions: plugins.From("2020-01-01"), Rules: plugins.Rules{ForceNew: []string{"properties..name"}}}},
		"rule without checks": {{Type: "Microsoft.Test/things", Versions: plugins.From("2020-01-01"), Rules: plugins.Rules{Validate: map[string][]plugins.Check{"name": nil}}}},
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
