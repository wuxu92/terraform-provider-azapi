package keyvault_test

import (
	"reflect"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/azure"
	aztypes "github.com/Azure/terraform-provider-azapi/internal/azure/types"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/keyvault"
	"github.com/Azure/terraform-provider-azapi/utils"
)

func vaultPlugin(t *testing.T) *plugins.Plugin {
	t.Helper()
	r, err := plugins.NewRegistry(keyvault.Vaults())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return r.Lookup("Microsoft.KeyVault/vaults", "2025-05-01")
}

func vaultDefinition(t *testing.T, version string) *aztypes.ResourceType {
	t.Helper()
	def, err := azure.GetResourceDefinition("Microsoft.KeyVault/vaults", version)
	if err != nil || def == nil {
		t.Fatalf("loading definition %s: %v", version, err)
	}
	return def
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
				"virtualNetworkRules": []any{map[string]any{
					"id": "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Network/virtualNetworks/vnet/subnets/default",
				}},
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

	def := vaultDefinition(t, "2025-05-01")
	if findings := p.Validate(vault("kv-demo-01", valid()), def); len(findings) != 0 {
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
		{"ipv6 ip rule", "kvdemo", func(p map[string]any) {
			p["networkAcls"].(map[string]any)["ipRules"] = []any{map[string]any{"value": "2001:db8::/32"}}
		}, "properties.networkAcls.ipRules[0].value"},
		{"private ip rule", "kvdemo", func(p map[string]any) {
			p["networkAcls"].(map[string]any)["ipRules"] = []any{map[string]any{"value": "10.0.0.0/24"}}
		}, "properties.networkAcls.ipRules[0].value"},
		{"virtual network rule not a subnet", "kvdemo", func(p map[string]any) {
			p["networkAcls"].(map[string]any)["virtualNetworkRules"] = []any{map[string]any{
				"id": "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Network/virtualNetworks/vnet",
			}}
		}, "properties.networkAcls.virtualNetworkRules[0].id"},
		{"too many access policies", "kvdemo", func(p map[string]any) {
			p["accessPolicies"] = make([]any, 1025)
		}, "properties.accessPolicies"},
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
		findings := p.Validate(vault(c.vaultName, properties), def)
		if len(findings) != 1 || findings[0].Path != c.wantPath {
			t.Errorf("%s: findings = %v, want one at %s", c.name, findings, c.wantPath)
		}
	}

	// 2021-10-01 does not declare the rotation permissions, which the plugin
	// accepts in every version.
	keys := func(permissions ...any) map[string]any {
		return vault("kvdemo", map[string]any{"accessPolicies": []any{map[string]any{"permissions": map[string]any{"keys": permissions}}}})
	}
	if findings := p.Validate(keys("Rotate", "GetRotationPolicy", "Get"), vaultDefinition(t, "2021-10-01")); len(findings) != 0 {
		t.Errorf("rotation permissions on 2021-10-01: findings %v, want none", findings)
	}
	if findings := p.Validate(keys("Fly"), vaultDefinition(t, "2021-10-01")); len(findings) != 1 {
		t.Errorf("unknown permission on 2021-10-01: findings %v, want one", findings)
	}
}

func TestVaultRetentionIsFixed(t *testing.T) {
	p := vaultPlugin(t)
	retention := func(v any) map[string]any {
		return vault("kvdemo", map[string]any{"softDeleteRetentionInDays": v})
	}
	remote := map[string]any{"properties": map[string]any{"softDeleteRetentionInDays": 90.0}}
	cases := []struct {
		name                   string
		prior, planned, remote map[string]any
		reject                 bool
	}{
		{"create", nil, retention(30.0), nil, false},
		{"unchanged", retention(7.0), retention(7.0), remote, false},
		{"changed", retention(7.0), retention(30.0), nil, true},
		{"unknown", retention(7.0), retention(plugins.Unknown), nil, false},
		{"no longer configured", retention(7.0), vault("kvdemo", map[string]any{}), nil, false},
		{"set outside the configuration", vault("kvdemo", map[string]any{}), retention(30.0), remote, true},
		{"never set", vault("kvdemo", map[string]any{}), retention(30.0), map[string]any{}, false},
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Prior: c.prior, Planned: c.planned, Remote: c.remote})
		if (len(got.Findings) != 0) != c.reject || len(got.Replace) != 0 {
			t.Errorf("%s: PlanDiff = %+v, want reject=%v and no replacement", c.name, got, c.reject)
		}
	}
	got := p.RemoteDocument(map[string]any{"id": "x", "properties": map[string]any{"softDeleteRetentionInDays": 90.0, "tenantId": "t"}})
	if !reflect.DeepEqual(got, remote) {
		t.Errorf("RemoteDocument = %v, want %v", got, remote)
	}
}

func TestVaultRBACIgnoresAccessPolicies(t *testing.T) {
	p := vaultPlugin(t)
	got := p.PlanDiff(plugins.Diff{Planned: vault("kvdemo", map[string]any{
		"enableRbacAuthorization": true,
		"accessPolicies":          []any{map[string]any{"objectId": "026783dd-f731-44d5-8abd-ddf562c33b40"}},
	})}).Findings
	if len(got) != 1 || got[0].Path != "properties.accessPolicies" || got[0].Severity != plugins.Warning {
		t.Errorf("findings = %+v, want one warning at properties.accessPolicies", got)
	}
}

func TestVaultPreparePut(t *testing.T) {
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
			"update of a vault without policies",
			map[string]any{"properties": map[string]any{}},
			map[string]any{"properties": map[string]any{}},
			map[string]any{"properties": map[string]any{"accessPolicies": []any{}}},
		},
		{
			"configured empty list removes policies",
			map[string]any{"properties": map[string]any{"accessPolicies": []any{}}},
			remote,
			map[string]any{"properties": map[string]any{"accessPolicies": []any{}}},
		},
		{
			"create sends createMode",
			map[string]any{"properties": map[string]any{"createMode": "recover", "accessPolicies": []any{}}},
			nil,
			map[string]any{"properties": map[string]any{"createMode": "recover", "accessPolicies": []any{}}},
		},
		{
			"update omits createMode, which would keep the remote policies",
			map[string]any{"properties": map[string]any{"createMode": "recover", "accessPolicies": []any{}}},
			remote,
			map[string]any{"properties": map[string]any{"accessPolicies": []any{}}},
		},
	}
	for _, c := range cases {
		p.PreparePut(&plugins.Put{Body: c.body, Update: c.remote != nil, Remote: c.remote})
		if !reflect.DeepEqual(c.body, c.want) {
			t.Errorf("%s: body = %v, want %v", c.name, c.body, c.want)
		}
	}
}

// TestVaultDrift checks that a remote body Azure writes differently from the
// configuration reads back as the configuration.
func TestVaultDrift(t *testing.T) {
	p := vaultPlugin(t)
	config := map[string]any{"properties": map[string]any{
		"sku": map[string]any{"name": "standard"},
		"networkAcls": map[string]any{
			"defaultAction": "deny",
			"bypass":        "azureservices",
			"ipRules":       []any{map[string]any{"value": "203.0.113.4"}, map[string]any{"value": "203.0.113.0/24"}},
		},
		"accessPolicies": []any{map[string]any{"permissions": map[string]any{"keys": []any{"Get", "List"}}}},
	}}
	remote := map[string]any{"properties": map[string]any{
		"sku": map[string]any{"name": "Standard"},
		"networkAcls": map[string]any{
			"defaultAction": "Deny",
			"bypass":        "AzureServices",
			"ipRules":       []any{map[string]any{"value": "203.0.113.0/24"}, map[string]any{"value": "203.0.113.4/32"}},
		},
		// Permissions come back re-cased and in another order.
		"accessPolicies": []any{map[string]any{"permissions": map[string]any{"keys": []any{"list", "get"}}}},
	}}
	option := utils.UpdateJsonOption{Equivalent: p.Equivalent, ListUniqueIdProperty: p.ListKeys()}
	// ipRules come back reordered and with a /32 suffix; the list key matches
	// them by value.
	if got := utils.UpdateObject(config, remote, option); !reflect.DeepEqual(got, config) {
		t.Errorf("UpdateObject = %v, want the configuration %v", got, config)
	}
}
