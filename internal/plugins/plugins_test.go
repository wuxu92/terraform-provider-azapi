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
		"default without value": withRules(plugins.Rules{Defaults: map[string]any{"properties.a": nil}}),
		"array in KeepRemote":   withRules(plugins.Rules{KeepRemote: []string{"properties.items[].a"}}),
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

// TestVersionedRulesRunFunctionsInOrder checks that CustomizeDiff and BeforePut
// of the plugin and of a versioned set both run, the plugin's first.
func TestVersionedRulesRunFunctionsInOrder(t *testing.T) {
	mark := func(name string) plugins.Rules {
		return plugins.Rules{
			CustomizeDiff: func(plugins.Diff) plugins.DiffResult {
				return plugins.DiffResult{Findings: []plugins.Finding{{Path: "name", Message: name}}}
			},
			BeforePut: func(put *plugins.Put) {
				s, _ := plugins.String(put.Body, "properties.trace")
				plugins.Set(put.Body, "properties.trace", s+name)
			},
		}
	}
	p := mustRegistry(t, plugins.Plugin{
		Type:      "Microsoft.Test/things",
		Versions:  plugins.From("2020-01-01"),
		Rules:     mark("base,"),
		Versioned: []plugins.VersionedRules{{Versions: plugins.From("2024-01-01"), Rules: mark("2024")}},
	}).Lookup("Microsoft.Test/things", "2024-01-01")

	findings := p.PlanDiff(plugins.Diff{Planned: map[string]any{}}).Findings
	if len(findings) != 2 || findings[0].Message != "base," || findings[1].Message != "2024" {
		t.Errorf("CustomizeDiff findings = %+v, want base, then 2024", findings)
	}
	put := plugins.Put{Body: map[string]any{}}
	p.PreparePut(&put)
	if got, _ := plugins.String(put.Body, "properties.trace"); got != "base,2024" {
		t.Errorf("BeforePut trace = %q, want %q", got, "base,2024")
	}
}

// TestVersionedRulesKeepEveryRule checks that splitting a plugin at a
// versioned range keeps every kind of rule, from the plugin and from the set.
// Setting every Rules field here makes a new field fail until mergeRules
// handles it.
func TestVersionedRulesKeepEveryRule(t *testing.T) {
	full := plugins.Rules{
		Unsupported:   "is not supported",
		Validate:      map[string][]plugins.Check{"properties.a": {plugins.UUID}},
		Deprecated:    map[string]string{"properties.b": "is deprecated"},
		Defaults:      map[string]any{"properties.c": true},
		ForceNew:      []string{"properties.d"},
		Requirements:  []plugins.Requirement{{Path: "properties.e", Then: plugins.Present("properties.e"), Message: "m"}},
		Transitions:   map[string][]plugins.Transition{"properties.f": plugins.Immutable("m")},
		Retired:       []plugins.Retirement{{Path: "properties.g", Values: []string{"old"}, Message: "m"}},
		CustomizeDiff: func(plugins.Diff) plugins.DiffResult { return plugins.DiffResult{} },
		RemotePaths:   []string{"properties.h"},
		PutDefaults:   []plugins.PutDefault{{Path: "properties.i", Value: "x"}},
		KeepRemote:    []string{"properties.j"},
		CreateOnly:    []string{"properties.n"},
		Strip:         []plugins.StripRule{{Path: "properties.k", When: plugins.Present("properties.k")}},
		BeforePut:     func(*plugins.Put) {},
		Equivalent:    map[string]plugins.Equivalence{"properties.l": plugins.IgnoreCase},
		ListKeys:      map[string]string{"properties.m": "name"},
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
			Type:      "Microsoft.Test/things",
			Versions:  plugins.From("2020-01-01"),
			Rules:     rules[0],
			Versioned: []plugins.VersionedRules{{Versions: plugins.From("2024-01-01"), Rules: rules[1]}},
		}).Lookup("Microsoft.Test/things", "2024-01-01")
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
			"legacy":        false,
		},
	}
	type finding struct {
		path     string
		severity plugins.Severity
	}
	var got []finding
	for _, f := range p.Validate(doc, nil) {
		got = append(got, finding{f.Path, f.Severity})
	}
	want := []finding{
		{"name", plugins.Error},
		{"properties.retentionDays", plugins.Error},
		{"properties.rules[1].cidr", plugins.Error},
		{"properties.tags[2]", plugins.Error},
		{"properties.legacy", plugins.Warning},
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
		{"newly configured", map[string]any{}, zone("2"), nil, true},
		{"newly configured as remote", map[string]any{}, zone("3"), zone("3"), false},
		{"newly configured as the default", map[string]any{}, zone("1"), nil, false},
		{"newly configured over the default", map[string]any{}, zone("1"), zone("2"), true},
		{"no longer configured", zone("2"), props(map[string]any{}), nil, false},
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Prior: c.prior, Planned: c.planned, Remote: c.remote})
		if (len(got.Replace) != 0) != c.replace {
			t.Errorf("%s: Replace = %v, want replace=%v", c.name, got.Replace, c.replace)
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
		{"Equal absent", plugins.Equal("properties.missing", true), false, false},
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
		{"Compare absent", plugins.Compare("properties.missing", plugins.AtLeast, 1), false, false},
		{"ComparePaths", plugins.ComparePaths("properties.count", plugins.LessThan, "properties.limit"), true, true},
		{"ComparePaths absent", plugins.ComparePaths("properties.count", plugins.LessThan, "properties.missing"), false, false},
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
	for _, kind := range []any{"StorageV2", plugins.Unknown, nil} {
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
		{"update without prior value reads the default", nfsOnly, nil, true},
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
		{"immutable first set", props(map[string]any{}), doc("days", 30.0), nil, "", "", ""},
		{"immutable unknown", doc("days", 7.0), doc("days", plugins.Unknown), nil, "", "", ""},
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
	retired := func(since string) *plugins.Plugin {
		return testPlugin(t, plugins.Rules{Retired: []plugins.Retirement{
			{Path: "properties.tls", Values: []string{"TLS1_0"}, Since: since, Message: "use TLS1_2"},
		}})
	}
	tls := func(v string) map[string]any { return props(map[string]any{"tls": v}) }
	cases := []struct {
		name           string
		since          string
		prior, planned map[string]any
		want           []plugins.Finding
	}{
		{"create", "", nil, tls("tls1_0"), []plugins.Finding{{Path: "properties.tls", Message: "is tls1_0, which is retired: use TLS1_2"}}},
		{"change to retired", "", tls("TLS1_2"), tls("TLS1_0"), []plugins.Finding{{Path: "properties.tls", Message: "is TLS1_0, which is retired: use TLS1_2"}}},
		{"kept", "2000-01-01", tls("TLS1_0"), tls("TLS1_0"), []plugins.Finding{{Path: "properties.tls", Message: "is TLS1_0, which is retired: use TLS1_2", Severity: plugins.Warning}}},
		{"not yet retired", "2999-01-01", nil, tls("TLS1_0"), nil},
		{"other value", "", nil, tls("TLS1_2"), nil},
	}
	for _, c := range cases {
		if got := retired(c.since).PlanDiff(plugins.Diff{Prior: c.prior, Planned: c.planned}).Findings; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: findings = %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestPreparePut(t *testing.T) {
	p := testPlugin(t, plugins.Rules{
		KeepRemote: []string{"properties.encryption.infra"},
		PutDefaults: []plugins.PutDefault{
			{Path: "properties.policies", Value: []any{}},
			{Path: "properties.tier", Value: "Hot", When: plugins.OneOf("kind", "StorageV2")},
		},
		Strip: []plugins.StripRule{
			{Path: "properties.multichannel", When: plugins.Not(plugins.HasPrefix("sku.name", "Premium_"))},
		},
	})
	remote := props(map[string]any{"policies": []any{"p1"}, "encryption": map[string]any{"infra": true}, "tier": "Cool"})
	withKind := func(kind string, properties map[string]any) map[string]any {
		return map[string]any{"kind": kind, "properties": properties}
	}
	cases := []struct {
		name         string
		body, remote map[string]any
		want         map[string]any
	}{
		{"create gets defaults and missing objects", map[string]any{}, nil, props(map[string]any{"policies": []any{}})},
		{"update sends the remote value", props(map[string]any{}), remote, props(map[string]any{"policies": []any{"p1"}})},
		{"update without a remote value sends the default", props(map[string]any{}), props(map[string]any{}), props(map[string]any{"policies": []any{}})},
		{"configured value wins", props(map[string]any{"policies": []any{"p2"}}), remote, props(map[string]any{"policies": []any{"p2"}})},
		{"remote kept inside a sent parent", props(map[string]any{"policies": []any{}, "encryption": map[string]any{"key": "k"}}), remote,
			props(map[string]any{"policies": []any{}, "encryption": map[string]any{"key": "k", "infra": true}})},
		{"conditional default on create", withKind("StorageV2", map[string]any{}), nil,
			withKind("StorageV2", map[string]any{"policies": []any{}, "tier": "Hot"})},
		{"conditional default when the condition fails", withKind("Storage", map[string]any{}), nil,
			withKind("Storage", map[string]any{"policies": []any{}})},
		{"conditional default keeps the remote value on update", withKind("StorageV2", map[string]any{}), remote,
			withKind("StorageV2", map[string]any{"policies": []any{"p1"}, "tier": "Cool"})},
		{"strip", map[string]any{"sku": map[string]any{"name": "Standard_LRS"}, "properties": map[string]any{"policies": []any{}, "multichannel": map[string]any{}}}, nil,
			map[string]any{"sku": map[string]any{"name": "Standard_LRS"}, "properties": map[string]any{"policies": []any{}}}},
		{"no strip", map[string]any{"sku": map[string]any{"name": "Premium_LRS"}, "properties": map[string]any{"policies": []any{}, "multichannel": map[string]any{}}}, nil,
			map[string]any{"sku": map[string]any{"name": "Premium_LRS"}, "properties": map[string]any{"policies": []any{}, "multichannel": map[string]any{}}}},
	}
	for _, c := range cases {
		p.PreparePut(&plugins.Put{Body: c.body, Remote: c.remote})
		if !reflect.DeepEqual(c.body, c.want) {
			t.Errorf("%s: body = %v, want %v", c.name, c.body, c.want)
		}
	}

	// PutDefaults and Strip conditions read remote values, so the update must
	// fetch them.
	for name, rules := range map[string]plugins.Rules{
		"put default": {PutDefaults: []plugins.PutDefault{{Path: "properties.a", Value: 1}}},
		"strip":       {Strip: []plugins.StripRule{{Path: "properties.a", When: plugins.Equal("properties.b", true)}}},
	} {
		if !testPlugin(t, rules).PutNeedsRemote() {
			t.Errorf("%s: PutNeedsRemote = false, want true", name)
		}
	}
	if testPlugin(t, plugins.Rules{ForceNew: []string{"properties.a"}}).PutNeedsRemote() {
		t.Error("ForceNew alone: PutNeedsRemote = true, want false")
	}

	// CreateOnly reads no remote values: an update without them still omits
	// the property, and a create sends it.
	createOnly := testPlugin(t, plugins.Rules{CreateOnly: []string{"properties.mode"}})
	if createOnly.PutNeedsRemote() {
		t.Error("CreateOnly alone: PutNeedsRemote = true, want false")
	}
	for _, update := range []bool{false, true} {
		body := props(map[string]any{"mode": "recover", "tier": "Hot"})
		createOnly.PreparePut(&plugins.Put{Body: body, Update: update})
		want := props(map[string]any{"mode": "recover", "tier": "Hot"})
		if update {
			want = props(map[string]any{"tier": "Hot"})
		}
		if !reflect.DeepEqual(body, want) {
			t.Errorf("Update=%v: body = %v, want %v", update, body, want)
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
			KeepRemote: []string{"properties.accessPolicie"},
			CreateOnly: []string{"properties.createMod"},
			Equivalent: map[string]plugins.Equivalence{"properties.networkAcls.ipRules[].valu": plugins.IgnoreCase},
			ListKeys:   map[string]string{"properties.networkAcls.ipRules": "valu"},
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
