package keyvault

import (
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// Vaults returns the plugin for Microsoft.KeyVault/vaults.
//
// Rules port AzureRM's azurerm_key_vault validation (validate.VaultName,
// access_policy_schema.go, the network_acls and soft_delete_retention_days
// schema, the access policy limit, the subnet IDs of network rules, the
// update-time retention check and the case-insensitive and set comparisons of
// its read). The API rejections they predict were confirmed against the live
// API (2023-02-01 and 2025-05-01):
//   - an unknown access-policy permission: "An invalid value was provided for
//     'accessPolicies[0].Permissions.keys'"
//   - softDeleteRetentionInDays outside 7-90
//   - enablePurgeProtection = false: "cannot be set to false"
//   - a retention change: "has been set already and it can't be modified"
//   - a PUT without accessPolicies: "The parameter accessPolicies is not
//     specified", with or without RBAC authorization
//
// The bicep definition states that access policies are ignored when RBAC
// authorization is enabled; that rule is a warning.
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
				"properties.sku.family":                {plugins.OneOfIgnoreCase("A")},
				"properties.softDeleteRetentionInDays": {plugins.IntBetween(7, 90)},
				"properties.enablePurgeProtection": {plugins.Forbid(
					"purge protection can only be enabled, and enabling it is irreversible; omit the property to leave it disabled", false)},
				"properties.networkAcls.defaultAction":                   {plugins.OneOfIgnoreCase("Allow", "Deny")},
				"properties.networkAcls.bypass":                          {plugins.OneOfIgnoreCase("AzureServices", "None")},
				"properties.networkAcls.ipRules[].value":                 {plugins.IPv4OrCIDR()},
				"properties.networkAcls.virtualNetworkRules[].id":        {plugins.ResourceID("Microsoft.Network/virtualNetworks/subnets")},
				"properties.accessPolicies":                              {plugins.MaxItems(1024)},
				"properties.accessPolicies[].objectId":                   {plugins.UUID},
				"properties.accessPolicies[].permissions.keys[]":         {plugins.OneOfIgnoreCase(keyPermissions...)},
				"properties.accessPolicies[].permissions.secrets[]":      {plugins.OneOfIgnoreCase(secretPermissions...)},
				"properties.accessPolicies[].permissions.certificates[]": {plugins.OneOfIgnoreCase(certificatePermissions...)},
				"properties.accessPolicies[].permissions.storage[]":      {plugins.OneOfIgnoreCase(storagePermissions...)},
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
			// The retention is fixed once set, also when it was set outside this
			// configuration, which RemotePaths makes visible.
			Transitions: map[string][]plugins.Transition{
				"properties.softDeleteRetentionInDays": plugins.Immutable(
					"cannot change from {from} to {to}: the retention period is fixed once set; create a new vault to use a different period"),
			},
			RemotePaths: []string{"properties.softDeleteRetentionInDays"},
			// The API rejects a PUT without accessPolicies even when the vault
			// uses RBAC authorization. A new vault gets an empty list; an update
			// keeps the policies Azure reports, so policies managed outside this
			// resource survive. Configure accessPolicies = [] to remove them.
			PutDefaults: map[string]any{"properties.accessPolicies": []any{}},
			KeepRemote:  []string{"properties.accessPolicies"},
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

var (
	keyPermissions = []string{
		"all", "Backup", "Create", "Decrypt", "Delete", "Encrypt", "Get", "GetRotationPolicy", "Import", "List",
		"Purge", "Recover", "Release", "Restore", "Rotate", "SetRotationPolicy", "Sign", "UnwrapKey", "Update",
		"Verify", "WrapKey",
	}
	secretPermissions = []string{
		"all", "Backup", "Delete", "Get", "List", "Purge", "Recover", "Restore", "Set",
	}
	certificatePermissions = []string{
		"all", "Backup", "Create", "Delete", "DeleteIssuers", "Get", "GetIssuers", "Import", "List", "ListIssuers",
		"ManageContacts", "ManageIssuers", "Purge", "Recover", "Restore", "SetIssuers", "Update",
	}
	storagePermissions = []string{
		"all", "Backup", "Delete", "DeleteSAS", "Get", "GetSAS", "List", "ListSAS", "Purge", "Recover",
		"RegenerateKey", "Restore", "Set", "SetSAS", "Update",
	}
)
