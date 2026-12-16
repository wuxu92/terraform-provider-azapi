package plugins_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/azure"
	aztypes "github.com/Azure/terraform-provider-azapi/internal/azure/types"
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

// testPlugin compiles rules for Microsoft.Test/things.
func testPlugin(t *testing.T, rules plugins.Rules) *plugins.Plugin {
	t.Helper()
	return mustRegistry(t, plugins.Plugin{Type: "Microsoft.Test/things", Versions: plugins.From("2020-01-01"), Rules: rules}).
		Lookup("Microsoft.Test/things", "2024-01-01")
}

func props(kv map[string]any) map[string]any { return map[string]any{"properties": kv} }

func TestRegistryLookup(t *testing.T) {
	r := mustRegistry(t,
		plugins.Plugin{Type: "Microsoft.Test/things", Versions: plugins.VersionRange{From: "2020-01-01", Until: "2023-01-01"}, Previews: true},
		plugins.Plugin{Type: "Microsoft.Test/things", Versions: plugins.From("2023-01-01"), Previews: true},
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
	versioned := func(base plugins.Rules, sets ...plugins.VersionedRules) []plugins.Plugin {
		return []plugins.Plugin{{Type: "Microsoft.Test/things", Versions: plugins.From("2020-01-01"), Rules: base, Versioned: sets}}
	}
	transition := map[string][]plugins.Transition{"properties.state": plugins.Immutable("m")}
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
		"relative path outside ForEach": withRules(plugins.Rules{Requirements: []plugins.Requirement{
			{Path: ".a", Then: plugins.Present(".a"), Message: "m"},
		}}),
		"transition without outcome": withRules(plugins.Rules{Transitions: map[string][]plugins.Transition{
			"properties.state": {{From: plugins.Is("Locked"), Message: "m"}},
		}}),
		"warn without message": withRules(plugins.Rules{Transitions: map[string][]plugins.Transition{
			"properties.state": {{To: plugins.Removed, Outcome: plugins.Warn}},
		}}),
		"array in transitions path": withRules(plugins.Rules{Transitions: map[string][]plugins.Transition{
			"properties.items[].state": {{Outcome: plugins.Allow}},
		}}),
		"retirement with bad date": withRules(plugins.Rules{Retired: []plugins.Retirement{
			{Path: "properties.tls", Values: []string{"TLS1_0"}, Since: "2025-13-01", Message: "m"},
		}}),
		"default without value":               withRules(plugins.Rules{Defaults: map[string]any{"properties.a": nil}}),
		"array in PreserveChildren":           withRules(plugins.Rules{PreserveChildren: []plugins.RequestRule{{Path: "properties.items[].a", Evidence: "e"}}}),
		"request rule without evidence":       withRules(plugins.Rules{OmitOnUpdate: []plugins.RequestRule{{Path: "properties.a"}}}),
		"SendChanges outside OmitOnUpdate":    withRules(plugins.Rules{PreserveChildren: []plugins.RequestRule{{Path: "properties.a", Evidence: "e", SendChanges: true}}}),
		"AsWarning inside All":                withRules(plugins.Rules{Validate: map[string][]plugins.Check{"name": {plugins.All(plugins.AsWarning(plugins.UUID))}}}),
		"resend immutable outside ForceNew":   withRules(plugins.Rules{ResendImmutable: []plugins.RequestRule{{Path: "properties.a", Evidence: "e"}}}),
		"required on create without upstream": withRules(plugins.Rules{RequiredOnCreate: []plugins.RequiredValue{{Path: "properties.a", Value: 1, Evidence: "e"}}}),
		"duplicate custom rule IDs": withRules(plugins.Rules{CustomizeDiff: []plugins.CustomRule{
			{ID: "c", Check: func(plugins.Diff) plugins.DiffResult { return plugins.DiffResult{} }},
			{ID: "c", Check: func(plugins.Diff) plugins.DiffResult { return plugins.DiffResult{} }},
		}}),
		"enforced without VerifiedThrough": {{Type: "Microsoft.Test/things", Versions: plugins.From("2020-01-01"), Enforce: true}},
		"VerifiedThrough without Enforce":  {{Type: "Microsoft.Test/things", Versions: plugins.From("2020-01-01"), VerifiedThrough: "2024-01-01"}},
		"VerifiedThrough outside the range": {{Type: "Microsoft.Test/things", Versions: plugins.VersionRange{From: "2020-01-01", Until: "2022-01-01"},
			Enforce: true, VerifiedThrough: "2023-01-01"}},
		"KnownValues inside Any": withRules(plugins.Rules{Validate: map[string][]plugins.Check{
			"properties.a": {plugins.Any(plugins.UUID, plugins.KnownValues())},
		}}),
		"versioned rules before the plugin range": versioned(plugins.Rules{}, plugins.VersionedRules{
			Versions: plugins.From("2019-01-01"), Rules: plugins.Rules{ForceNew: []string{"properties.a"}},
		}),
		"versioned rules after a closed plugin range": {{
			Type: "Microsoft.Test/things", Versions: plugins.VersionRange{From: "2020-01-01", Until: "2024-01-01"},
			Versioned: []plugins.VersionedRules{{Versions: plugins.From("2023-01-01"), Rules: plugins.Rules{ForceNew: []string{"properties.a"}}}},
		}},
		"empty versioned range": versioned(plugins.Rules{}, plugins.VersionedRules{
			Versions: plugins.VersionRange{From: "2024-01-01", Until: "2024-01-01"}, Rules: plugins.Rules{ForceNew: []string{"properties.a"}},
		}),
		"malformed path in versioned rules": versioned(plugins.Rules{}, plugins.VersionedRules{
			Versions: plugins.From("2024-01-01"), Rules: plugins.Rules{ForceNew: []string{"properties..a"}},
		}),
		"transitions of one path in two rule sets": versioned(plugins.Rules{Transitions: transition}, plugins.VersionedRules{
			Versions: plugins.From("2024-01-01"), Rules: plugins.Rules{Transitions: transition},
		}),
		"unsupported in two rule sets": versioned(plugins.Rules{Unsupported: "m"}, plugins.VersionedRules{
			Versions: plugins.From("2024-01-01"), Rules: plugins.Rules{Unsupported: "m"},
		}),
		"versioned plugin overlapping another plugin": {
			{Type: "Microsoft.Test/things", Versions: plugins.VersionRange{From: "2018-01-01", Until: "2021-01-01"}},
			versioned(plugins.Rules{ForceNew: []string{"properties.a"}})[0],
		},
		"two equivalent paths for one array": withRules(plugins.Rules{Equivalent: map[string]plugins.Equivalence{
			"properties.items": plugins.SetIgnoreCase, "properties.items[]": plugins.IgnoreCase,
		}}),
	}
	for name, ps := range cases {
		if _, err := plugins.NewRegistry(ps...); err == nil {
			t.Errorf("%s: NewRegistry succeeded, want error", name)
		}
	}
}

// TestVersionedRules checks that each API version gets the plugin's rules plus
// every versioned set whose range contains it: a behavior that ended in
// 2026-01-01, a property added in 2026-01-01, and a check added in 2024-01-01.
func TestVersionedRules(t *testing.T) {
	r := mustRegistry(t, plugins.Plugin{
		Type:     "Microsoft.Test/things",
		Versions: plugins.From("2020-01-01"),
		Previews: true,
		Rules:    plugins.Rules{Validate: map[string][]plugins.Check{"name": {plugins.StringLength(3, 5)}}},
		Versioned: []plugins.VersionedRules{
			{
				Versions: plugins.VersionRange{From: "2020-01-01", Until: "2026-01-01"},
				Rules:    plugins.Rules{ForceNew: []string{"properties.sku"}},
			},
			{
				Versions: plugins.From("2026-01-01"),
				Rules:    plugins.Rules{Validate: map[string][]plugins.Check{"properties.size": {plugins.IntBetween(1, 10)}}},
			},
			{
				Versions: plugins.From("2024-01-01"),
				Rules:    plugins.Rules{Validate: map[string][]plugins.Check{"name": {plugins.StringMatch(`^[a-z]+$`, "must be lowercase letters")}}},
			},
		},
	})
	prior := map[string]any{"name": "ABCDEFG", "properties": map[string]any{"sku": "A"}}
	planned := map[string]any{"name": "ABCDEFG", "properties": map[string]any{"sku": "B", "size": 11.0}}
	const (
		length    = "must be between 3 and 5 characters long"
		lowercase = "must be lowercase letters"
		size      = "must be between 1 and 10"
	)
	cases := []struct {
		version string
		want    []string // finding path: message prefix, in order
		replace bool
	}{
		{"2023-06-01", []string{"name: " + length}, true},
		{"2025-12-01-preview", []string{"name: " + length, "name: " + lowercase}, true},
		{"2026-01-01-preview", []string{"name: " + length, "name: " + lowercase, "properties.size: " + size}, false},
		{"2030-01-01", []string{"name: " + length, "name: " + lowercase, "properties.size: " + size}, false},
	}
	for _, c := range cases {
		p := r.Lookup("Microsoft.Test/things", c.version)
		if p == nil {
			t.Errorf("%s: no plugin", c.version)
			continue
		}
		var got []string
		for _, f := range p.Validate(planned, nil) {
			got = append(got, f.Path+": "+f.Message)
		}
		if len(got) != len(c.want) {
			t.Errorf("%s: findings %q, want %q", c.version, got, c.want)
		} else {
			for i := range got {
				if !strings.HasPrefix(got[i], c.want[i]) {
					t.Errorf("%s: finding %d = %q, want prefix %q", c.version, i, got[i], c.want[i])
				}
			}
		}
		if replaced := len(p.PlanDiff(plugins.Diff{Prior: prior, Planned: planned}).Replace) != 0; replaced != c.replace {
			t.Errorf("%s: replacement = %v, want %v", c.version, replaced, c.replace)
		}
	}
	if p := r.Lookup("Microsoft.Test/things", "2019-12-01"); p != nil {
		t.Errorf("2019-12-01: Lookup = %s, want no plugin", p.Versions)
	}
}

// TestVersionedRulesGap checks that versions no rule set covers get no plugin.
func TestVersionedRulesGap(t *testing.T) {
	forceNew := plugins.Rules{ForceNew: []string{"properties.sku"}}
	r := mustRegistry(t, plugins.Plugin{
		Type:     "Microsoft.Test/things",
		Versions: plugins.From("2020-01-01"),
		Versioned: []plugins.VersionedRules{
			{Versions: plugins.VersionRange{From: "2020-01-01", Until: "2025-01-01"}, Rules: forceNew},
			{Versions: plugins.From("2026-01-01"), Rules: forceNew},
		},
	})
	for version, want := range map[string]bool{"2024-12-01": true, "2025-01-01": false, "2025-06-01-preview": false, "2026-01-01": true} {
		if got := r.Lookup("Microsoft.Test/things", version) != nil; got != want {
			t.Errorf("%s: plugin found = %v, want %v", version, got, want)
		}
	}
}

// TestVersionedRulesRunCustomRulesInOrder checks that CustomizeDiff of the
// plugin and of a versioned set both run, the plugin's first, and that each
// finding carries its rule ID.
func TestVersionedRulesRunCustomRulesInOrder(t *testing.T) {
	mark := func(name string) plugins.Rules {
		return plugins.Rules{CustomizeDiff: []plugins.CustomRule{{
			ID: "mark_" + name,
			Check: func(plugins.Diff) plugins.DiffResult {
				return plugins.DiffResult{Findings: []plugins.Finding{{Path: "name", Message: name}}}
			},
		}}}
	}
	p := mustRegistry(t, plugins.Plugin{
		Type:      "Microsoft.Test/things",
		Versions:  plugins.From("2020-01-01"),
		Rules:     mark("base"),
		Versioned: []plugins.VersionedRules{{Versions: plugins.From("2024-01-01"), Rules: mark("2024")}},
	}).Lookup("Microsoft.Test/things", "2024-01-01")

	findings := p.PlanDiff(plugins.Diff{Planned: map[string]any{}}).Findings
	if len(findings) != 2 || findings[0].Message != "base" || findings[0].Rule != "mark_base" ||
		findings[1].Message != "2024" || findings[1].Rule != "mark_2024" {
		t.Errorf("CustomizeDiff findings = %+v, want base, then 2024, with their rule IDs", findings)
	}
}

// TestVersionedRulesKeepEveryRule checks that splitting a plugin at a
// versioned range keeps every kind of rule, from the plugin and from the set.
// Setting every Rules field here makes a new field fail until mergeRules
// handles it.
func TestVersionedRulesKeepEveryRule(t *testing.T) {
	full := plugins.Rules{
		Unsupported:      "is not supported",
		Validate:         map[string][]plugins.Check{"properties.a": {plugins.UUID}},
		Deprecated:       map[string]string{"properties.b": "is deprecated"},
		Defaults:         map[string]any{"properties.c": true},
		ForceNew:         []string{"properties.d", "properties.k"},
		Requirements:     []plugins.Requirement{{Path: "properties.e", Then: plugins.Present("properties.e"), Message: "m"}},
		Transitions:      map[string][]plugins.Transition{"properties.f": plugins.Immutable("m")},
		Retired:          []plugins.Retirement{{Path: "properties.g", Values: []string{"old"}, Message: "m"}},
		CustomizeDiff:    []plugins.CustomRule{{ID: "c", Check: func(plugins.Diff) plugins.DiffResult { return plugins.DiffResult{} }}},
		RemotePaths:      []string{"properties.h"},
		PreserveChildren: []plugins.RequestRule{{Path: "properties.j", Evidence: "e"}},
		ResendImmutable:  []plugins.RequestRule{{Path: "properties.k", Evidence: "e"}},
		OmitOnUpdate:     []plugins.RequestRule{{Path: "properties.n", Evidence: "e"}},
		ClearOnRemove:    []plugins.RequestRule{{Path: "properties.o", Evidence: "e"}},
		RequiredOnCreate: []plugins.RequiredValue{{Path: "properties.i", Value: "x", Evidence: "e", Upstream: "u"}},
		Equivalent:       map[string]plugins.Equivalence{"properties.l": plugins.IgnoreCase},
		ListKeys:         map[string]string{"properties.m": "name"},
	}
	other := plugins.Rules{Validate: map[string][]plugins.Check{"properties.z": {plugins.UUID}}}
	fields := reflect.TypeOf(full)
	for i := range fields.NumField() {
		if reflect.ValueOf(full).Field(i).IsZero() {
			t.Fatalf("set Rules.%s in this test", fields.Field(i).Name)
		}
	}
	for name, rules := range map[string][2]plugins.Rules{"plugin rules": {full, other}, "versioned rules": {other, full}} {
		p := mustRegistry(t, plugins.Plugin{
			Type:            "Microsoft.Test/things",
			Versions:        plugins.From("2020-01-01"),
			Previews:        true,
			Enforce:         true,
			VerifiedThrough: "2025-01-01",
			Rules:           rules[0],
			Versioned:       []plugins.VersionedRules{{Versions: plugins.From("2024-01-01"), Rules: rules[1]}},
		}).Lookup("Microsoft.Test/things", "2024-01-01-preview")
		if p == nil {
			t.Fatalf("%s: no plugin covers 2024-01-01-preview", name)
		}
		if !p.Previews || !p.Enforce || p.VerifiedThrough != "2025-01-01" {
			t.Errorf("%s: piece has Previews=%v Enforce=%v VerifiedThrough=%q, want the plugin's", name, p.Previews, p.Enforce, p.VerifiedThrough)
		}
		got := reflect.ValueOf(p.Rules)
		for i := range fields.NumField() {
			if got.Field(i).IsZero() {
				t.Errorf("%s: Rules.%s was dropped when merging", name, fields.Field(i).Name)
			}
		}
	}
}

func TestValidate(t *testing.T) {
	p := testPlugin(t, plugins.Rules{
		Validate: map[string][]plugins.Check{
			"name":                     {plugins.StringLength(3, 5)},
			"properties.rules[].cidr":  {plugins.IPv4OrCIDR()},
			"properties.tags[]":        {plugins.OneOfIgnoreCase("Red", "Blue")},
			"properties.retentionDays": {plugins.IntBetween(7, 90)},
			"properties.tenantId":      {plugins.AsWarning(plugins.UUID)},
		},
		Deprecated: map[string]string{"properties.legacy": "is deprecated; use properties.modern"},
	})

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
			"tenantId":      "contoso",
			"legacy":        false,
		},
	}
	type finding struct {
		rule     string
		path     string
		severity plugins.Severity
	}
	var got []finding
	for _, f := range p.Validate(doc, nil) {
		got = append(got, finding{f.Rule, f.Path, f.Severity})
	}
	want := []finding{
		{"validate:name", "name", plugins.Error},
		{"validate:properties.retentionDays", "properties.retentionDays", plugins.Error},
		{"validate:properties.rules[].cidr", "properties.rules[1].cidr", plugins.Error},
		{"validate:properties.tags[]", "properties.tags[2]", plugins.Error},
		{"validate:properties.tenantId", "properties.tenantId", plugins.Warning},
		{"deprecated:properties.legacy", "properties.legacy", plugins.Warning},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("findings = %v, want %v", got, want)
	}

	if findings := p.Validate(map[string]any{"name": plugins.Unknown, "properties": plugins.Unknown}, nil); len(findings) != 0 {
		t.Errorf("unknown values produced findings: %v", findings)
	}
}

func TestKnownValues(t *testing.T) {
	definition := func(version string) *aztypes.ResourceType {
		def, err := azure.GetResourceDefinition("Microsoft.Storage/storageAccounts", version)
		if err != nil || def == nil {
			t.Fatalf("loading definition %s: %v", version, err)
		}
		return def
	}
	p := mustRegistry(t, plugins.Plugin{
		Type:     "Microsoft.Storage/storageAccounts",
		Versions: plugins.From("2023-05-01"),
		Rules: plugins.Rules{Validate: map[string][]plugins.Check{
			"sku.name":                       {plugins.KnownValues()},
			"properties.publicNetworkAccess": {plugins.KnownValues("Preview")},
			"properties.networkAcls.bypass":  {plugins.DelimitedKnownValues(",")},
		}},
	}).Lookup("Microsoft.Storage/storageAccounts", "2025-06-01")
	doc := func(sku, access, bypass string) map[string]any {
		return map[string]any{
			"sku": map[string]any{"name": sku},
			"properties": map[string]any{
				"publicNetworkAccess": access,
				"networkAcls":         map[string]any{"bypass": bypass},
			},
		}
	}
	cases := []struct {
		name    string
		version string
		doc     map[string]any
		want    []string // finding paths
	}{
		{"known values in any case", "2025-06-01", doc("standard_lrs", "disabled", "Logging, metrics"), nil},
		{"value of a later version", "2023-05-01", doc("StandardV2_LRS", "Enabled", "None"), []string{"sku.name"}},
		{"value of this version", "2025-06-01", doc("StandardV2_LRS", "Enabled", "None"), nil},
		{"extra value", "2023-05-01", doc("Standard_LRS", "Preview", "None"), nil},
		{"unknown values", "2025-06-01", doc("Standard_XRS", "Sometimes", "Logging, Everything"),
			[]string{"properties.networkAcls.bypass", "properties.publicNetworkAccess", "sku.name"}},
	}
	for _, c := range cases {
		var got []string
		for _, f := range p.Validate(c.doc, definition(c.version)) {
			got = append(got, f.Path)
			if f.Severity != plugins.Warning {
				t.Errorf("%s: finding at %s has severity %v, want Warning", c.name, f.Path, f.Severity)
			}
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: findings at %v, want %v", c.name, got, c.want)
		}
	}
	if findings := p.Validate(doc("Standard_XRS", "Sometimes", "Everything"), nil); len(findings) != 0 {
		t.Errorf("without a definition: findings %v, want none", findings)
	}
}

func TestPlanDiffForceNew(t *testing.T) {
	p := testPlugin(t, plugins.Rules{
		ForceNew:   []string{"properties.zone", "properties.ip"},
		Defaults:   map[string]any{"properties.zone": "1"},
		Equivalent: map[string]plugins.Equivalence{"properties.ip": plugins.IPv4HostAsCIDR32},
	})
	zone := func(v any) map[string]any { return props(map[string]any{"zone": v}) }
	ip := func(v any) map[string]any { return props(map[string]any{"ip": v}) }
	cases := []struct {
		name                   string
		prior, planned, remote map[string]any
		replace                bool
	}{
		{"create", nil, zone("2"), nil, false},
		{"unchanged", zone("2"), zone("2"), nil, false},
		{"changed", zone("2"), zone("3"), nil, true},
		{"changed only in case", zone("a"), zone("A"), nil, false},
		{"equivalent", ip("203.0.113.4/32"), ip("203.0.113.4"), nil, false},
		{"unknown", zone("2"), zone(plugins.Unknown), nil, true},
		{"unknown parent", zone("2"), map[string]any{"properties": plugins.Unknown}, nil, true},
		{"hidden", zone("2"), zone(plugins.Hidden), nil, false},
		{"explicit null", zone("2"), zone(nil), zone("2"), false},
		{"explicit null without remote values", zone("2"), zone(nil), nil, false},
		{"newly configured without remote values", map[string]any{}, zone("2"), nil, false},
		{"newly configured over the remote value", map[string]any{}, zone("2"), zone("3"), true},
		{"newly configured as remote", map[string]any{}, zone("3"), zone("3"), false},
		{"newly configured as the default", map[string]any{}, zone("1"), map[string]any{}, false},
		{"newly configured over the default", map[string]any{}, zone("2"), map[string]any{}, true},
		{"no longer configured", zone("2"), props(map[string]any{}), nil, false},
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Prior: c.prior, Planned: c.planned, Remote: c.remote})
		if (len(got.Replace) != 0) != c.replace {
			t.Errorf("%s: Replace = %v, want replace=%v", c.name, got.Replace, c.replace)
		}
		for _, f := range got.Replace {
			if f.Rule != "force_new:"+f.Path {
				t.Errorf("%s: replacement %+v has rule %q", c.name, f, f.Rule)
			}
		}
	}
}

// TestRemoteDocument checks that the values kept for the next plan are the
// RemotePaths and ForceNew values, which the prior side reads when the state
// lacks a property.
func TestRemoteDocument(t *testing.T) {
	p := testPlugin(t, plugins.Rules{
		RemotePaths: []string{"properties.days"},
		ForceNew:    []string{"properties.zone", "properties.days"},
	})
	got := p.RemoteDocument(props(map[string]any{"days": 7.0, "zone": "1", "other": "x"}))
	if want := props(map[string]any{"days": 7.0, "zone": "1"}); !reflect.DeepEqual(got, want) {
		t.Errorf("RemoteDocument = %v, want %v", got, want)
	}
	if got := testPlugin(t, plugins.Rules{}).RemoteDocument(props(map[string]any{"days": 7.0})); got != nil {
		t.Errorf("RemoteDocument without RemotePaths or ForceNew = %v, want nil", got)
	}
}

func TestConditions(t *testing.T) {
	doc := map[string]any{"kind": "StorageV2", "sku": map[string]any{"name": "Premium_LRS"}, "properties": map[string]any{
		"isHnsEnabled": true, "accessTier": plugins.Unknown, "count": 7.0, "limit": 10.0, "tenant": "ABC",
		"owner": map[string]any{"tenant": "abc"}, "list": []any{}, "obj": map[string]any{"a": 1.0},
	}}
	cases := []struct {
		name         string
		c            plugins.Condition
		holds, known bool
	}{
		{"Equal string folds case", plugins.Equal("kind", "storagev2"), true, true},
		{"Equal bool", plugins.Equal("properties.isHnsEnabled", false), false, true},
		{"Equal int matches JSON number", plugins.Equal("properties.count", 7), true, true},
		{"Equal absent", plugins.Equal("properties.missing", true), false, true},
		{"Equal unknown", plugins.Equal("properties.accessTier", "Hot"), false, false},
		{"OneOf", plugins.OneOf("kind", "BlobStorage", "StorageV2"), true, true},
		{"HasPrefix", plugins.HasPrefix("sku.name", "premium_"), true, true},
		{"Present set", plugins.Present("kind"), true, true},
		{"Present absent", plugins.Present("properties.missing"), false, true},
		{"Present unknown", plugins.Present("properties.accessTier"), false, false},
		{"Absent absent", plugins.Absent("properties.missing"), true, true},
		{"Absent unknown", plugins.Absent("properties.accessTier"), false, false},
		{"Empty list", plugins.Empty("properties.list"), true, true},
		{"Empty absent", plugins.Empty("properties.missing"), true, true},
		{"Empty object with entries", plugins.Empty("properties.obj"), false, true},
		{"Empty scalar", plugins.Empty("kind"), false, true},
		{"Empty unknown", plugins.Empty("properties.accessTier"), false, false},
		{"Compare", plugins.Compare("properties.count", plugins.LessThan, 7), false, true},
		{"Compare at most", plugins.Compare("properties.count", plugins.AtMost, 7), true, true},
		{"Compare absent", plugins.Compare("properties.missing", plugins.AtLeast, 1), false, true},
		{"ComparePaths", plugins.ComparePaths("properties.count", plugins.LessThan, "properties.limit"), true, true},
		{"ComparePaths absent", plugins.ComparePaths("properties.count", plugins.LessThan, "properties.missing"), false, true},
		{"EqualPaths folds case", plugins.EqualPaths("properties.tenant", "properties.owner.tenant"), true, true},
		{"EqualPaths unknown", plugins.EqualPaths("properties.tenant", "properties.accessTier"), false, false},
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
	p := testPlugin(t, plugins.Rules{Requirements: []plugins.Requirement{{
		Path:    "properties.isHnsEnabled",
		When:    plugins.Equal("properties.isHnsEnabled", true),
		Then:    plugins.OneOf("kind", "StorageV2"),
		Message: `cannot be true when kind is "{kind}"`,
	}}})
	doc := func(kind any) map[string]any {
		return map[string]any{"kind": kind, "properties": map[string]any{"isHnsEnabled": true}}
	}
	for _, prior := range []map[string]any{nil, doc("FileStorage")} {
		got := p.PlanDiff(plugins.Diff{Prior: prior, Planned: doc("FileStorage")}).Findings
		if len(got) != 1 || got[0].Path != "properties.isHnsEnabled" || got[0].Message != `cannot be true when kind is "FileStorage"` {
			t.Errorf("prior %v: findings %+v", prior, got)
		}
	}
	for _, kind := range []any{"StorageV2", plugins.Unknown} {
		if got := p.PlanDiff(plugins.Diff{Planned: doc(kind)}); len(got.Findings) != 0 {
			t.Errorf("kind %v: unexpected findings %+v", kind, got.Findings)
		}
	}
}

// TestRequirementFallback checks what a value condition reads for a property
// the plan omits: the remote value, else the prior value, else the default.
func TestRequirementFallback(t *testing.T) {
	p := testPlugin(t, plugins.Rules{
		Defaults: map[string]any{"properties.hns": false},
		Requirements: []plugins.Requirement{{
			Path: "properties.nfs", When: plugins.Equal("properties.nfs", true), Then: plugins.Equal("properties.hns", true),
			Message: "needs hns",
		}},
	})
	nfsOnly := props(map[string]any{"nfs": true})
	hns := func(v any) map[string]any { return props(map[string]any{"nfs": true, "hns": v}) }
	cases := []struct {
		name          string
		prior, remote map[string]any
		wantRejection bool
	}{
		{"create reads the default", nil, nil, true},
		{"update keeps the prior value", hns(true), nil, false},
		{"update without prior value or remote values is not known", nfsOnly, nil, false},
		{"update without prior value reads the default when Azure lacks it", nfsOnly, map[string]any{}, true},
		{"remote wins over prior", hns(false), props(map[string]any{"hns": true}), false},
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Prior: c.prior, Planned: nfsOnly, Remote: c.remote}).Findings
		if (len(got) != 0) != c.wantRejection {
			t.Errorf("%s: findings %+v, want rejection=%v", c.name, got, c.wantRejection)
		}
	}
}

func TestRequirementShorthands(t *testing.T) {
	p := testPlugin(t, plugins.Rules{Requirements: append([]plugins.Requirement{
		plugins.ExactlyOneOf("properties.a", "properties.b"),
		plugins.ConflictsWith("properties.c", "properties.d"),
		plugins.ForEach("properties.policies", plugins.Requirement{
			Path: ".tenantId", When: plugins.Present(".tenantId"), Then: plugins.EqualPaths(".tenantId", "properties.tenantId"),
			Message: "must equal `properties.tenantId` ({properties.tenantId}), got {.tenantId}",
		}),
		{Path: "properties.e", On: plugins.Create, Then: plugins.Absent("properties.e"), Message: "is update-only", Severity: plugins.Warning},
	}, plugins.RequiredWhen(plugins.Equal("properties.mode", "AD"), "must be set when mode is AD", "properties.ad.domain", "properties.ad.sid")...)})

	type finding struct {
		path     string
		message  string
		severity plugins.Severity
	}
	check := func(name string, prior, planned map[string]any, want ...finding) {
		t.Helper()
		var got []finding
		for _, f := range p.PlanDiff(plugins.Diff{Prior: prior, Planned: planned}).Findings {
			got = append(got, finding{f.Path, f.Message, f.Severity})
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: findings = %+v, want %+v", name, got, want)
		}
	}
	exactly := finding{"properties.a", "is one of `properties.a`, `properties.b`, of which exactly one must be set", plugins.Error}

	check("valid", nil, props(map[string]any{"a": 1.0}))
	check("none of exactly one", nil, props(map[string]any{}), exactly)
	check("both of exactly one", nil, props(map[string]any{"a": 1.0, "b": 2.0}), exactly)
	check("exactly one unknown", nil, props(map[string]any{"a": 1.0, "b": plugins.Unknown}))
	check("conflict", nil, props(map[string]any{"a": 1.0, "c": 1.0, "d": 1.0}),
		finding{"properties.c", "cannot be set together with `properties.d`", plugins.Error})
	check("for each", nil, props(map[string]any{"a": 1.0, "tenantId": "T1", "policies": []any{
		map[string]any{"tenantId": "t1"},
		map[string]any{"tenantId": "T2"},
		map[string]any{},
		map[string]any{"tenantId": plugins.Unknown},
	}}), finding{"properties.policies[1].tenantId", "must equal `properties.tenantId` (T1), got T2", plugins.Error})
	check("create only", nil, props(map[string]any{"a": 1.0, "e": true}),
		finding{"properties.e", "is update-only", plugins.Warning})
	check("create only on update", props(map[string]any{}), props(map[string]any{"a": 1.0, "e": true}))
	check("required when", nil, props(map[string]any{"a": 1.0, "mode": "ad", "ad": map[string]any{"domain": "x"}}),
		finding{"properties.ad.sid", "must be set when mode is AD", plugins.Error})
}

func TestPlanDiffTransitions(t *testing.T) {
	p := testPlugin(t, plugins.Rules{Transitions: map[string][]plugins.Transition{
		"properties.state": {
			{To: plugins.IsUnknownValue, Outcome: plugins.Allow},
			{From: plugins.Creating, To: plugins.Is("Locked"), Outcome: plugins.Reject, Message: "cannot start as {to}"},
			{From: plugins.Is("Locked"), Outcome: plugins.Replace, Message: "cannot leave {from} for {to}"},
		},
		"properties.enabled": {plugins.OneWay(true, false, plugins.Replace, "cannot change from {from} to {to} in place")},
		"properties.size":    {plugins.NoDecrease(plugins.Reject, "cannot shrink from {from} to {to}")},
		"properties.tier":    {plugins.NoDowngrade([]string{"Basic", "Standard", "Premium"}, plugins.Replace, "downgrade from {from} to {to}")},
		"properties.policy":  {{To: plugins.Removed, Outcome: plugins.Warn, Message: "removal keeps {from}"}},
		"properties.days":    plugins.Immutable("cannot change from {from} to {to}"),
	}})
	doc := func(key string, v any) map[string]any { return props(map[string]any{key: v}) }
	cases := []struct {
		name                   string
		prior, planned, remote map[string]any
		reject, replace, warn  string
	}{
		{"create rejected", nil, doc("state", "Locked"), nil, "cannot start as Locked", "", ""},
		{"create allowed", nil, doc("state", "Unlocked"), nil, "", "", ""},
		{"unchanged ignoring case", doc("state", "Locked"), doc("state", "locked"), nil, "", "", ""},
		{"replace", doc("state", "Locked"), doc("state", "Unlocked"), nil, "", "cannot leave Locked for Unlocked", ""},
		{"unknown allowed", doc("state", "Locked"), doc("state", plugins.Unknown), nil, "", "", ""},
		{"removed without a Removed rule", doc("state", "Locked"), props(map[string]any{}), nil, "", "", ""},
		{"no rule matches", doc("state", "Disabled"), doc("state", "Unlocked"), nil, "", "", ""},
		{"bool one way", doc("enabled", true), doc("enabled", false), nil, "", "cannot change from true to false in place", ""},
		{"bool other way", doc("enabled", false), doc("enabled", true), nil, "", "", ""},
		{"number decreased", doc("size", 128.0), doc("size", 64.0), nil, "cannot shrink from 128 to 64", "", ""},
		{"number increased", doc("size", 64.0), doc("size", 128.0), nil, "", "", ""},
		{"downgrade", doc("tier", "Premium"), doc("tier", "basic"), nil, "", "downgrade from Premium to basic", ""},
		{"upgrade", doc("tier", "Basic"), doc("tier", "Premium"), nil, "", "", ""},
		{"removed object", doc("policy", map[string]any{"days": 1.0}), props(map[string]any{}), nil, "", "", "removal keeps an object"},
		{"immutable", doc("days", 7.0), doc("days", 30.0), nil, "cannot change from 7 to 30", "", ""},
		{"immutable set outside config", props(map[string]any{}), doc("days", 30.0), doc("days", 90.0), "cannot change from 90 to 30", "", ""},
		{"immutable first set", props(map[string]any{}), doc("days", 30.0), map[string]any{}, "", "", ""},
		{"immutable without remote values", props(map[string]any{}), doc("days", 30.0), nil, "", "", ""},
		{"immutable unknown", doc("days", 7.0), doc("days", plugins.Unknown), nil, "", "", ""},
		{"immutable hidden", doc("days", 7.0), doc("days", plugins.Hidden), nil, "", "", ""},
	}
	message := func(fs []plugins.Finding, severity plugins.Severity) string {
		for _, f := range fs {
			if f.Severity == severity {
				return f.Message
			}
		}
		return ""
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Prior: c.prior, Planned: c.planned, Remote: c.remote})
		if message(got.Findings, plugins.Error) != c.reject || message(got.Replace, plugins.Error) != c.replace || message(got.Findings, plugins.Warning) != c.warn {
			t.Errorf("%s: %+v, want reject %q replace %q warn %q", c.name, got, c.reject, c.replace, c.warn)
		}
	}
}

func TestPlanDiffRetired(t *testing.T) {
	retired := func(since string, severity plugins.Severity) *plugins.Plugin {
		return testPlugin(t, plugins.Rules{Retired: []plugins.Retirement{
			{Path: "properties.tls", Values: []string{"TLS1_0"}, Since: since, Message: "use TLS1_2", Severity: severity},
		}})
	}
	tls := func(v string) map[string]any { return props(map[string]any{"tls": v}) }
	const rule = "retired:properties.tls"
	cases := []struct {
		name           string
		since, date    string
		severity       plugins.Severity
		prior, planned map[string]any
		want           []plugins.Finding
	}{
		{"create", "", "", plugins.Error, nil, tls("tls1_0"), []plugins.Finding{{Rule: rule, Path: "properties.tls", Message: "is tls1_0, which is retired: use TLS1_2"}}},
		{"change to retired", "", "", plugins.Error, tls("TLS1_2"), tls("TLS1_0"), []plugins.Finding{{Rule: rule, Path: "properties.tls", Message: "is TLS1_0, which is retired: use TLS1_2"}}},
		{"kept", "2000-01-01", "2026-01-01", plugins.Error, tls("TLS1_0"), tls("TLS1_0"), []plugins.Finding{{Rule: rule, Path: "properties.tls", Message: "is TLS1_0, which is retired: use TLS1_2", Severity: plugins.Warning}}},
		{"since without a date", "2000-01-01", "", plugins.Error, nil, tls("TLS1_0"), nil},
		{"not yet retired", "2999-01-01", "2026-01-01", plugins.Error, nil, tls("TLS1_0"), nil},
		{"other value", "", "", plugins.Error, nil, tls("TLS1_2"), nil},
		{"warning severity on create", "", "", plugins.Warning, nil, tls("TLS1_0"), []plugins.Finding{{Rule: rule, Path: "properties.tls", Message: "is TLS1_0, which is retired: use TLS1_2", Severity: plugins.Warning}}},
	}
	for _, c := range cases {
		if got := retired(c.since, c.severity).PlanDiff(plugins.Diff{Prior: c.prior, Planned: c.planned, Date: c.date}).Findings; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: findings = %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestPreparePut(t *testing.T) {
	p := testPlugin(t, plugins.Rules{
		ForceNew:         []string{"properties.encryption.infra"},
		PreserveChildren: []plugins.RequestRule{{Path: "properties.policies", Evidence: "e"}},
		ResendImmutable:  []plugins.RequestRule{{Path: "properties.encryption.infra", Evidence: "e"}},
		OmitOnUpdate:     []plugins.RequestRule{{Path: "properties.mode", Evidence: "e"}},
		ClearOnRemove:    []plugins.RequestRule{{Path: "properties.description", Evidence: "e"}},
		RequiredOnCreate: []plugins.RequiredValue{
			{Path: "properties.policies", Value: []any{}, Evidence: "e", Upstream: "u"},
			{Path: "properties.tier", Value: "Hot", When: plugins.OneOf("kind", "StorageV2"), Evidence: "e", Upstream: "u"},
		},
	})
	remote := props(map[string]any{"policies": []any{"p1"}, "encryption": map[string]any{"infra": true}, "mode": "default", "description": "d"})
	withKind := func(kind string, properties map[string]any) map[string]any {
		return map[string]any{"kind": kind, "properties": properties}
	}
	cases := []struct {
		name   string
		body   map[string]any
		update bool
		remote map[string]any
		owned  []string
		want   map[string]any
		rules  []string
	}{
		{"create sends required values", map[string]any{}, false, nil, nil,
			props(map[string]any{"policies": []any{}}), []string{"required_on_create:properties.policies"}},
		{"create with a condition", withKind("StorageV2", map[string]any{"mode": "recover"}), false, nil, nil,
			withKind("StorageV2", map[string]any{"mode": "recover", "policies": []any{}, "tier": "Hot"}),
			[]string{"required_on_create:properties.policies", "required_on_create:properties.tier"}},
		{"create when the condition fails", withKind("Storage", map[string]any{}), false, nil, nil,
			withKind("Storage", map[string]any{"policies": []any{}}), []string{"required_on_create:properties.policies"}},
		{"update preserves children", props(map[string]any{}), true, remote, nil,
			props(map[string]any{"policies": []any{"p1"}}), []string{"preserve_children:properties.policies"}},
		{"update without remote values only omits", props(map[string]any{"mode": "recover"}), true, nil, nil,
			props(map[string]any{}), []string{"omit_on_update:properties.mode"}},
		{"configured value wins", props(map[string]any{"policies": []any{"p2"}}), true, remote, nil,
			props(map[string]any{"policies": []any{"p2"}}), nil},
		{"immutable resent inside a sent parent", props(map[string]any{"policies": []any{}, "encryption": map[string]any{"key": "k"}}), true, remote, nil,
			props(map[string]any{"policies": []any{}, "encryption": map[string]any{"key": "k", "infra": true}}), []string{"resend_immutable:properties.encryption.infra"}},
		{"owned value removed is cleared", props(map[string]any{"policies": []any{}}), true, remote, []string{"properties.description"},
			props(map[string]any{"policies": []any{}, "description": nil}), []string{"clear_on_remove:properties.description"}},
		{"imported value is kept", props(map[string]any{"policies": []any{}}), true, remote, nil,
			props(map[string]any{"policies": []any{}}), nil},
	}
	for _, c := range cases {
		edits := p.PreparePut(&plugins.Put{Body: c.body, Update: c.update, Remote: c.remote, Owned: c.owned}, nil)
		if !reflect.DeepEqual(c.body, c.want) {
			t.Errorf("%s: body = %v, want %v", c.name, c.body, c.want)
		}
		var rules []string
		for _, e := range edits {
			rules = append(rules, e.Rule)
		}
		if !reflect.DeepEqual(rules, c.rules) {
			t.Errorf("%s: edits %v, want %v", c.name, rules, c.rules)
		}
	}

	// skip leaves a rule out.
	body := props(map[string]any{})
	p.PreparePut(&plugins.Put{Body: body, Update: true, Remote: remote}, func(id string) bool { return id == "preserve_children:properties.policies" })
	if want := props(map[string]any{}); !reflect.DeepEqual(body, want) {
		t.Errorf("skipped rule: body = %v, want %v", body, want)
	}

	// Writable reduces copied children to the writable properties.
	body = props(map[string]any{})
	writable := func(doc map[string]any) map[string]any { return props(map[string]any{"policies": []any{"w"}}) }
	p.PreparePut(&plugins.Put{Body: body, Update: true, Remote: remote, Writable: writable}, nil)
	if want := props(map[string]any{"policies": []any{"w"}}); !reflect.DeepEqual(body, want) {
		t.Errorf("writable: body = %v, want %v", body, want)
	}
}

func TestPutNeedsRemote(t *testing.T) {
	p := testPlugin(t, plugins.Rules{
		ForceNew:         []string{"properties.encryption.infra"},
		PreserveChildren: []plugins.RequestRule{{Path: "properties.policies", Evidence: "e"}},
		ResendImmutable:  []plugins.RequestRule{{Path: "properties.encryption.infra", Evidence: "e"}},
		OmitOnUpdate:     []plugins.RequestRule{{Path: "properties.mode", Evidence: "e"}},
		ClearOnRemove:    []plugins.RequestRule{{Path: "properties.description", Evidence: "e"}},
	})
	policies := []any{}
	cases := []struct {
		name  string
		body  map[string]any
		owned []string
		want  bool
	}{
		{"omitted child", props(map[string]any{}), nil, true},
		{"everything sent", props(map[string]any{"policies": policies}), nil, false},
		{"parent of an immutable sent", props(map[string]any{"policies": policies, "encryption": map[string]any{}}), nil, true},
		{"owned value removed", props(map[string]any{"policies": policies}), []string{"properties.description"}, true},
		{"owned value sent", props(map[string]any{"policies": policies, "description": "d"}), []string{"properties.description"}, false},
	}
	for _, c := range cases {
		if got := p.PutNeedsRemote(c.body, c.owned, nil); got != c.want {
			t.Errorf("%s: PutNeedsRemote = %v, want %v", c.name, got, c.want)
		}
	}
	if p.PutNeedsRemote(props(map[string]any{}), nil, func(string) bool { return true }) {
		t.Error("every rule skipped: PutNeedsRemote = true, want false")
	}
	if testPlugin(t, plugins.Rules{OmitOnUpdate: []plugins.RequestRule{{Path: "properties.mode", Evidence: "e"}}}).PutNeedsRemote(props(map[string]any{}), nil, nil) {
		t.Error("OmitOnUpdate alone: PutNeedsRemote = true, want false")
	}
}

// TestRuleInfoKinds checks that every rule reports the Rules field it is
// declared in, and that its ID starts with that kind unless the declaration
// names the rule.
func TestRuleInfoKinds(t *testing.T) {
	p := testPlugin(t, plugins.Rules{
		Unsupported:      "u",
		Validate:         map[string][]plugins.Check{"properties.v": {plugins.StringLength(1, 2)}},
		Deprecated:       map[string]string{"properties.d": "m"},
		ForceNew:         []string{"properties.f"},
		Requirements:     []plugins.Requirement{{Path: "properties.r", When: plugins.Present("properties.r"), Then: plugins.Present("properties.v"), Message: "m"}},
		Transitions:      map[string][]plugins.Transition{"properties.t": plugins.Immutable("m")},
		Retired:          []plugins.Retirement{{Path: "properties.o", Values: []string{"x"}, Message: "m"}},
		CustomizeDiff:    []plugins.CustomRule{{ID: "custom", Path: "properties.c", Summary: "s", Check: func(plugins.Diff) plugins.DiffResult { return plugins.DiffResult{} }}},
		PreserveChildren: []plugins.RequestRule{{Path: "properties.p", Evidence: "e"}},
		ResendImmutable:  []plugins.RequestRule{{Path: "properties.f", Evidence: "e"}},
		OmitOnUpdate:     []plugins.RequestRule{{Path: "properties.n", Evidence: "e"}},
		ClearOnRemove:    []plugins.RequestRule{{Path: "properties.l", Evidence: "e"}},
		RequiredOnCreate: []plugins.RequiredValue{{Path: "properties.i", Value: "x", Evidence: "e", Upstream: "u"}},
		Equivalent:       map[string]plugins.Equivalence{"properties.e": plugins.Location},
		ListKeys:         map[string]string{"properties.k": "name"},
	})
	kinds := map[plugins.RuleKind]bool{}
	for _, info := range p.RuleInfos() {
		kinds[info.Kind] = true
		switch info.Kind {
		case plugins.KindCustomizeDiff:
		case plugins.KindUnsupported:
			if info.ID != string(info.Kind) {
				t.Errorf("rule %s has kind %s", info.ID, info.Kind)
			}
		default:
			if !strings.HasPrefix(info.ID, string(info.Kind)+":") {
				t.Errorf("rule %s has kind %s", info.ID, info.Kind)
			}
		}
	}
	if len(kinds) != 15 {
		t.Errorf("the rules have %d kinds, want 15: %v", len(kinds), kinds)
	}
}

// TestOmitOnUpdateSendChanges checks that a SendChanges rule omits only a
// value that is the same as Azure's, Defaults included, and sends a change.
func TestOmitOnUpdateSendChanges(t *testing.T) {
	p := testPlugin(t, plugins.Rules{
		Defaults:     map[string]any{"properties.infra": false},
		OmitOnUpdate: []plugins.RequestRule{{Path: "properties.infra", Evidence: "e", SendChanges: true}},
	})
	const rule = "omit_on_update:properties.infra"
	infra := func(v any) map[string]any { return props(map[string]any{"infra": v, "other": 1}) }
	cases := []struct {
		name     string
		body     map[string]any
		remote   map[string]any
		omitted  bool
		planEdit bool
	}{
		{"same as Azure", infra(true), infra(true), true, true},
		{"same as the default", infra(false), props(map[string]any{}), true, true},
		{"changed", infra(true), infra(false), false, true},
		{"changed from the default", infra(true), props(map[string]any{}), false, true},
		{"without remote values", infra(true), nil, false, true},
		{"not sent", props(map[string]any{"other": 1}), infra(true), false, false},
	}
	for _, c := range cases {
		if got, want := p.PutNeedsRemote(c.body, nil, nil), c.planEdit; got != want {
			t.Errorf("%s: PutNeedsRemote = %v, want %v", c.name, got, want)
		}
		if got := len(p.PlannedEdits(c.body, true, nil, nil)) == 1; got != c.planEdit {
			t.Errorf("%s: planned edit = %v, want %v", c.name, got, c.planEdit)
		}
		sent := lookupInfra(c.body)
		edits := p.PreparePut(&plugins.Put{Body: c.body, Update: true, Remote: c.remote}, nil)
		if got := len(edits) == 1 && edits[0].Rule == rule; got != c.omitted {
			t.Errorf("%s: omitted = %v, want %v (edits %v)", c.name, got, c.omitted, edits)
		}
		if after := lookupInfra(c.body); (c.omitted && after != nil) || (!c.omitted && after != sent) {
			t.Errorf("%s: infra after PreparePut = %v, sent %v, want omitted %v", c.name, after, sent, c.omitted)
		}
	}
}

// TestOmitOnUpdateNull checks that an update omits an explicit null of an
// OmitOnUpdate path, with or without SendChanges, and reports it.
func TestOmitOnUpdateNull(t *testing.T) {
	for _, sendChanges := range []bool{false, true} {
		p := testPlugin(t, plugins.Rules{
			Defaults:     map[string]any{"properties.infra": false},
			OmitOnUpdate: []plugins.RequestRule{{Path: "properties.infra", Evidence: "e", SendChanges: sendChanges}},
		})
		body := props(map[string]any{"infra": nil, "other": 1})
		if edits := p.PlannedEdits(body, true, nil, nil); len(edits) != 1 || !strings.Contains(edits[0].Message, "is null") {
			t.Errorf("SendChanges %t: PlannedEdits = %+v, want the null omitted", sendChanges, edits)
		}
		edits := p.PreparePut(&plugins.Put{Body: body, Update: true, Remote: props(map[string]any{"infra": true})}, nil)
		if len(edits) != 1 || edits[0].Rule != "omit_on_update:properties.infra" {
			t.Errorf("SendChanges %t: PreparePut edits = %+v, want the null omitted", sendChanges, edits)
		}
		if want := props(map[string]any{"other": 1}); !reflect.DeepEqual(body, want) {
			t.Errorf("SendChanges %t: body = %v, want %v", sendChanges, body, want)
		}
	}
}

// TestWithoutIgnoredPaths checks that ignored paths take the prior value, or
// are removed, in a copy of the planned document.
func TestWithoutIgnoredPaths(t *testing.T) {
	planned := map[string]any{"properties": map[string]any{"a": 2.0, "b": "new", "c": true}}
	prior := map[string]any{"properties": map[string]any{"a": 1.0, "c": true}}
	got := plugins.WithoutIgnoredPaths(planned, prior, []string{"properties.a", "properties.b"})
	if want := map[string]any{"properties": map[string]any{"a": 1.0, "c": true}}; !reflect.DeepEqual(got, want) {
		t.Errorf("WithoutIgnoredPaths = %#v, want %#v", got, want)
	}
	if want := map[string]any{"properties": map[string]any{"a": 2.0, "b": "new", "c": true}}; !reflect.DeepEqual(planned, want) {
		t.Errorf("planned = %#v after WithoutIgnoredPaths, want it unchanged", planned)
	}

	unknown := map[string]any{"properties": map[string]any{"a": plugins.Unknown, "d": plugins.Unknown}}
	got = plugins.WithoutIgnoredPaths(unknown, prior, []string{"properties.a"})
	if v, _ := plugins.Value(got, "properties.a"); v != 1.0 {
		t.Errorf("ignored unknown value = %v, want the prior 1", v)
	}
	if v, _ := plugins.Value(got, "properties.d"); !plugins.IsUnknown(v) {
		t.Errorf("value not ignored = %v, want it kept Unknown", v)
	}
}

func lookupInfra(body map[string]any) any {
	return body["properties"].(map[string]any)["infra"]
}

// TestClearOnRemoveOwned checks that only values the configuration set are
// cleared: OwnedPaths records them, and a value never owned is kept.
func TestClearOnRemoveOwned(t *testing.T) {
	p := testPlugin(t, plugins.Rules{ClearOnRemove: []plugins.RequestRule{
		{Path: "properties.description", Evidence: "e"},
		{Path: "properties.condition", Evidence: "e"},
	}})
	owned := p.OwnedPaths(props(map[string]any{"description": "d"}))
	if want := []string{"properties.description"}; !reflect.DeepEqual(owned, want) {
		t.Fatalf("OwnedPaths = %v, want %v", owned, want)
	}
	body := props(map[string]any{})
	remote := props(map[string]any{"description": "d", "condition": "imported"})
	p.PreparePut(&plugins.Put{Body: body, Update: true, Remote: remote, Owned: owned}, nil)
	if want := props(map[string]any{"description": nil}); !reflect.DeepEqual(body, want) {
		t.Errorf("body = %v, want %v", body, want)
	}
	edits := p.PlannedEdits(props(map[string]any{}), true, owned, nil)
	if len(edits) != 1 || edits[0].Rule != "clear_on_remove:properties.description" {
		t.Errorf("PlannedEdits = %+v, want one clear of properties.description", edits)
	}
}

func TestClearsOnUpdate(t *testing.T) {
	p := testPlugin(t, plugins.Rules{ClearOnRemove: []plugins.RequestRule{{Path: "properties.description", Evidence: "e"}}})
	owned := []string{"properties.description"}
	remote := props(map[string]any{"description": "d"})
	skipRule := func(id string) bool { return id == "clear_on_remove:properties.description" }
	cases := []struct {
		name         string
		body, remote map[string]any
		owned        []string
		skip         func(string) bool
		want         bool
	}{
		{"owned, omitted, Azure has it", props(map[string]any{}), remote, owned, nil, true},
		{"explicit null counts as omitted", props(map[string]any{"description": nil}), remote, owned, nil, true},
		{"not owned", props(map[string]any{}), remote, nil, nil, false},
		{"Azure lacks it", props(map[string]any{}), props(map[string]any{}), owned, nil, false},
		{"body sets it", props(map[string]any{"description": "new"}), remote, owned, nil, false},
		{"rule skipped", props(map[string]any{}), remote, owned, skipRule, false},
	}
	for _, c := range cases {
		if got := p.ClearsOnUpdate(c.body, c.remote, c.owned, c.skip); got != c.want {
			t.Errorf("%s: ClearsOnUpdate = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestEquivalences(t *testing.T) {
	cases := []struct {
		name           string
		eq             plugins.Equivalence
		config, remote any
		want           bool
	}{
		{"ignore case", plugins.IgnoreCase, "/subscriptions/x/resourceGroups/RG", "/subscriptions/x/resourcegroups/rg", true},
		{"ignore case non-string", plugins.IgnoreCase, 1.0, 1.0, false},
		{"csv set", plugins.CSVSetIgnoreCase(","), "Logging, Metrics", "metrics,logging", true},
		{"csv set differs", plugins.CSVSetIgnoreCase(","), "Logging", "Logging,Metrics", false},
		{"host as /32", plugins.IPv4HostAsCIDR32, "203.0.113.4", "203.0.113.4/32", true},
		{"other prefix", plugins.IPv4HostAsCIDR32, "203.0.113.4", "203.0.113.4/31", false},
		{"location", plugins.Location, "West US 2", "westus2", true},
		{"json text", plugins.JSONText, `{"a": 1, "b": [2]}`, `{"b":[2],"a":1}`, true},
		{"json text differs", plugins.JSONText, `{"a": 1}`, `{"a": 2}`, false},
		{"rfc3339", plugins.RFC3339Equal, "2024-01-02T03:04:05Z", "2024-01-02T04:04:05+01:00", true},
		{"set reordered and re-cased", plugins.SetIgnoreCase, []any{"Get", "List"}, []any{"list", "get"}, true},
		{"set differs", plugins.SetIgnoreCase, []any{"Get", "List"}, []any{"get", "delete"}, false},
		{"set item re-cased", plugins.SetIgnoreCase, "Get", "get", true},
		{"set of non-strings", plugins.SetIgnoreCase, []any{1.0}, []any{1.0}, false},
	}
	for _, c := range cases {
		if got := c.eq(c.config, c.remote); got != c.want {
			t.Errorf("%s = %v, want %v", c.name, got, c.want)
		}
	}

	p := testPlugin(t, plugins.Rules{Equivalent: map[string]plugins.Equivalence{"properties.rules[].ip": plugins.IPv4HostAsCIDR32}})
	if !p.Equivalent("properties.rules.ip", "203.0.113.4", "203.0.113.4/32") || p.Equivalent("properties.other", "a", "a") {
		t.Error("Equivalent does not address array elements by the array's path")
	}
}

// TestResolveRulePaths checks that the resolve gate covers the paths of every
// rule field, including the paths conditions, placeholders, ForEach, UniqueBy
// and ListKeys read, and the values of Defaults.
func TestResolveRulePaths(t *testing.T) {
	def, err := azure.GetResourceDefinition("Microsoft.KeyVault/vaults", "2025-05-01")
	if err != nil || def == nil {
		t.Fatalf("loading definition: %v", err)
	}
	r := mustRegistry(t, plugins.Plugin{
		Type:     "Microsoft.KeyVault/vaults",
		Versions: plugins.From("2019-09-01"),
		Rules: plugins.Rules{
			Validate: map[string][]plugins.Check{
				"properties.accessPolicies": {plugins.UniqueBy("objectId", "applicationI")},
				"properties.tenantId":       {plugins.KnownValues()},
			},
			Deprecated: map[string]string{"properties.vaultUr": "m"},
			Defaults: map[string]any{
				"properties.softDeleteRetentionInDays": 90,
				"properties.enableRbacAuthorization":   "yes",
			},
			Requirements: []plugins.Requirement{
				{
					Path:    "properties.enablePurgeProtection",
					When:    plugins.Equal("properties.enablePurgeProtection", true),
					Then:    plugins.Not(plugins.Equal("properties.enableSoftDelet", false)),
					Message: "cannot be true for a {properties.sku.nam} vault",
				},
				plugins.ForEach("properties.accessPolicies", plugins.Requirement{
					Path: ".tenantI", Then: plugins.EqualPaths(".tenantId", "properties.tenantId"), Message: "m",
				}),
			},
			Transitions: map[string][]plugins.Transition{
				"properties.networkAcls.defaultAction": {{Outcome: plugins.Allow}},
				"properties.publicNetworkAcces":        {{Outcome: plugins.Allow}},
			},
			PreserveChildren: []plugins.RequestRule{{Path: "properties.accessPolicie", Evidence: "e"}},
			OmitOnUpdate:     []plugins.RequestRule{{Path: "properties.createMod", Evidence: "e"}},
			Equivalent:       map[string]plugins.Equivalence{"properties.networkAcls.ipRules[].valu": plugins.IgnoreCase},
			ListKeys:         map[string]string{"properties.networkAcls.ipRules": "valu"},
		},
	})
	errs := r.Lookup("Microsoft.KeyVault/vaults", "2025-05-01").Resolve(def)
	var got []string
	for _, err := range errs {
		got = append(got, err.Error())
	}
	joined := strings.Join(got, "\n")
	for _, typo := range []string{
		"properties.accessPolicies[].applicationI", "properties.vaultUr", "properties.enableSoftDelet", "properties.sku.nam",
		"properties.accessPolicies[].tenantI", "properties.publicNetworkAcces", "properties.accessPolicie", "properties.createMod",
		"properties.networkAcls.ipRules[].valu", "properties.enableRbacAuthorization", "properties.tenantId",
	} {
		if !strings.Contains(joined, `"`+typo+`"`) {
			t.Errorf("Resolve did not report %q: %v", typo, got)
		}
	}
	// The ipRules typo is reported for both Equivalent and ListKeys.
	if len(got) != 12 {
		t.Errorf("Resolve = %v, want 12 errors", got)
	}
}
