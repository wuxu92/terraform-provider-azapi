package keyvault_test

import (
	"reflect"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/keyvault"
)

func vaultPlugin(t *testing.T) *plugins.Plugin {
	t.Helper()
	r, err := plugins.NewRegistry(keyvault.Vaults())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return r.Lookup("Microsoft.KeyVault/vaults", "2025-05-01")
}

func vault(name string, properties map[string]any) map[string]any {
	return map[string]any{"name": name, "location": "eastus2", "properties": properties}
}

func TestVaultValidate(t *testing.T) {
	p := vaultPlugin(t)
	valid := func() map[string]any {
		return map[string]any{
			"tenantId":                  "72031ed9-9b48-4bb7-804a-0d1a2a44e7be",
			"sku":                       map[string]any{"family": "A", "name": "standard"},
			"softDeleteRetentionInDays": 7.0,
			"enablePurgeProtection":     true,
			"networkAcls": map[string]any{
				"defaultAction": "Deny",
				"bypass":        "AzureServices",
				"ipRules":       []any{map[string]any{"value": "203.0.113.0/24"}},
			},
			"accessPolicies": []any{map[string]any{
				"tenantId": "72031ed9-9b48-4bb7-804a-0d1a2a44e7be",
				"objectId": "026783dd-f731-44d5-8abd-ddf562c33b40",
				"permissions": map[string]any{
					"keys":    []any{"get", "List", "all", "GetRotationPolicy"},
					"secrets": []any{"Get", "set"},
				},
			}},
		}
	}

	if findings := p.Validate(vault("kv-demo-01", valid())); len(findings) != 0 {
		t.Fatalf("valid vault: unexpected findings %v", findings)
	}

	cases := []struct {
		name      string
		vaultName string
		mutate    func(map[string]any)
		wantPath  string
	}{
		{"name too short", "kv", nil, "name"},
		{"name consecutive hyphens", "kv--demo", nil, "name"},
		{"name ends with hyphen", "kv-demo-", nil, "name"},
		{"name starts with digit", "1kvdemo", nil, "name"},
		{"retention above range", "kvdemo", func(p map[string]any) { p["softDeleteRetentionInDays"] = 91.0 }, "properties.softDeleteRetentionInDays"},
		{"purge protection false", "kvdemo", func(p map[string]any) { p["enablePurgeProtection"] = false }, "properties.enablePurgeProtection"},
		{"sku name", "kvdemo", func(p map[string]any) { p["sku"].(map[string]any)["name"] = "basic" }, "properties.sku.name"},
		{"ipv6 ip rule", "kvdemo", func(p map[string]any) {
			p["networkAcls"].(map[string]any)["ipRules"] = []any{map[string]any{"value": "2001:db8::/32"}}
		}, "properties.networkAcls.ipRules[0].value"},
		{"unknown key permission", "kvdemo", func(p map[string]any) {
			policy := p["accessPolicies"].([]any)[0].(map[string]any)
			policy["permissions"].(map[string]any)["keys"] = []any{"Get", "Fly"}
		}, "properties.accessPolicies[0].permissions.keys[1]"},
		{"object id not a uuid", "kvdemo", func(p map[string]any) {
			p["accessPolicies"].([]any)[0].(map[string]any)["objectId"] = "my-app"
		}, "properties.accessPolicies[0].objectId"},
	}
	for _, c := range cases {
		properties := valid()
		if c.mutate != nil {
			c.mutate(properties)
		}
		findings := p.Validate(vault(c.vaultName, properties))
		if len(findings) != 1 || findings[0].Path != c.wantPath {
			t.Errorf("%s: findings = %v, want one at %s", c.name, findings, c.wantPath)
		}
	}
}

func TestVaultRetentionIsFixed(t *testing.T) {
	p := vaultPlugin(t)
	retention := func(v any) map[string]any {
		return vault("kvdemo", map[string]any{"softDeleteRetentionInDays": v})
	}
	cases := []struct {
		name           string
		prior, planned map[string]any
		reject         bool
	}{
		{"create", nil, retention(30.0), false},
		{"unchanged", retention(7.0), retention(7.0), false},
		{"changed", retention(7.0), retention(30.0), true},
		{"unknown", retention(7.0), retention(plugins.Unknown), false},
		{"no longer configured", retention(7.0), vault("kvdemo", map[string]any{}), false},
		{"never configured", vault("kvdemo", map[string]any{}), retention(30.0), false},
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Prior: c.prior, Planned: c.planned})
		if (len(got.Findings) != 0) != c.reject || len(got.Replace) != 0 {
			t.Errorf("%s: PlanDiff = %+v, want reject=%v and no replacement", c.name, got, c.reject)
		}
	}
}

func TestVaultBeforePutAccessPolicies(t *testing.T) {
	p := vaultPlugin(t)
	remotePolicies := []any{map[string]any{"objectId": "026783dd-f731-44d5-8abd-ddf562c33b40"}}
	remote := map[string]any{"properties": map[string]any{"accessPolicies": remotePolicies}}
	cases := []struct {
		name   string
		body   map[string]any
		remote map[string]any
		want   map[string]any
	}{
		{
			"create without policies",
			map[string]any{"properties": map[string]any{"enableRbacAuthorization": true}},
			nil,
			map[string]any{"properties": map[string]any{"enableRbacAuthorization": true, "accessPolicies": []any{}}},
		},
		{
			"update without policies keeps remote",
			map[string]any{"properties": map[string]any{}},
			remote,
			map[string]any{"properties": map[string]any{"accessPolicies": remotePolicies}},
		},
		{
			"configured empty list removes policies",
			map[string]any{"properties": map[string]any{"accessPolicies": []any{}}},
			remote,
			map[string]any{"properties": map[string]any{"accessPolicies": []any{}}},
		},
		{
			"no properties",
			map[string]any{"location": "eastus2"},
			nil,
			map[string]any{"location": "eastus2"},
		},
	}
	for _, c := range cases {
		p.Rules.BeforePut(&plugins.Put{Body: c.body, Remote: c.remote})
		if !reflect.DeepEqual(c.body, c.want) {
			t.Errorf("%s: body = %v, want %v", c.name, c.body, c.want)
		}
	}
}
