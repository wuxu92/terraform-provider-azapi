package keyvault

import (
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// Vaults returns the plugin for Microsoft.KeyVault/vaults. The API errors its
// rules predict were confirmed live.
func Vaults() plugins.Plugin {
	return plugins.Plugin{
		Type:     "Microsoft.KeyVault/vaults",
		Versions: plugins.From("2019-09-01"),
		Enforce:  true,
		Rules: plugins.Rules{
			Validate: map[string][]plugins.Check{
				"name": {
					plugins.StringLength(3, 24),
					plugins.StringMatch(`^[a-zA-Z](-?[a-zA-Z0-9])*$`,
						"must start with a letter, end with a letter or digit, and contain only letters, digits and non-consecutive hyphens"),
				},
				"properties.sku.family":                {plugins.KnownValues()},
				"properties.softDeleteRetentionInDays": {plugins.IntBetween(7, 90)},
				"properties.enablePurgeProtection": {plugins.Forbid(
					"purge protection can only be enabled, and enabling it is irreversible; omit the property to leave it disabled", false)},
				"properties.networkAcls.defaultAction":                   {plugins.KnownValues()},
				"properties.networkAcls.bypass":                          {plugins.KnownValues()},
				"properties.networkAcls.ipRules[].value":                 {plugins.IPv4OrCIDR(plugins.PublicOnly())},
				"properties.networkAcls.virtualNetworkRules[].id":        {plugins.ResourceID("Microsoft.Network/virtualNetworks/subnets")},
				"properties.accessPolicies":                              {plugins.MaxItems(1024)},
				"properties.accessPolicies[].objectId":                   {plugins.UUID},
				"properties.accessPolicies[].permissions.keys[]":         {plugins.KnownValues("all", "release", "rotate", "getrotationpolicy", "setrotationpolicy")},
				"properties.accessPolicies[].permissions.secrets[]":      {plugins.KnownValues("all")},
				"properties.accessPolicies[].permissions.certificates[]": {plugins.KnownValues("all")},
				"properties.accessPolicies[].permissions.storage[]":      {plugins.KnownValues("all")},
			},
			Requirements: []plugins.Requirement{
				{
					Path:     "properties.accessPolicies",
					When:     plugins.Equal("properties.enableRbacAuthorization", true),
					Then:     plugins.Empty("properties.accessPolicies"),
					Message:  "is ignored by Azure when `properties.enableRbacAuthorization` is true",
					Severity: plugins.Warning,
				},
			},
			// RemotePaths also catches a retention set outside this configuration.
			Transitions: map[string][]plugins.Transition{
				"properties.softDeleteRetentionInDays": plugins.Immutable(
					"cannot change from {from} to {to}: the retention period is fixed once set; create a new vault to use a different period"),
			},
			RemotePaths: []string{"properties.softDeleteRetentionInDays"},
			// The API requires accessPolicies, even with RBAC authorization.
			PutDefaults: []plugins.PutDefault{{Path: "properties.accessPolicies", Value: []any{}}},
			// A PUT with createMode "recover" on an existing vault changes nothing.
			CreateOnly: []string{"properties.createMode"},
			Equivalent: map[string]plugins.Equivalence{
				"properties.sku.name":                                  plugins.IgnoreCase,
				"properties.networkAcls.defaultAction":                 plugins.IgnoreCase,
				"properties.networkAcls.bypass":                        plugins.IgnoreCase,
				"properties.networkAcls.ipRules[].value":               plugins.IPv4HostAsCIDR32,
				"properties.networkAcls.virtualNetworkRules[].id":      plugins.IgnoreCase,
				"properties.accessPolicies[].permissions.keys":         plugins.SetIgnoreCase,
				"properties.accessPolicies[].permissions.secrets":      plugins.SetIgnoreCase,
				"properties.accessPolicies[].permissions.certificates": plugins.SetIgnoreCase,
				"properties.accessPolicies[].permissions.storage":      plugins.SetIgnoreCase,
			},
			ListKeys: map[string]string{
				"properties.networkAcls.ipRules":             "value",
				"properties.networkAcls.virtualNetworkRules": "id",
			},
		},
	}
}
