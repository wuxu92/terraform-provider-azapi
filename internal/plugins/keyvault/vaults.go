// Package keyvault holds the resource plugins for Microsoft.KeyVault types.
package keyvault

import (
	"fmt"
	"reflect"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// Vaults returns the plugin for Microsoft.KeyVault/vaults.
//
// Rules port AzureRM's azurerm_key_vault validation (validate.VaultName,
// access_policy_schema.go, the network_acls and soft_delete_retention_days
// schema, and the update-time retention check). The API rejections they
// predict were confirmed against the live API (2023-02-01 and 2025-05-01):
//   - an unknown access-policy permission: "An invalid value was provided for
//     'accessPolicies[0].Permissions.keys'"
//   - softDeleteRetentionInDays outside 7-90
//   - enablePurgeProtection = false: "cannot be set to false"
//   - a retention change: "has been set already and it can't be modified"
//   - a PUT without accessPolicies: "The parameter accessPolicies is not
//     specified", with or without RBAC authorization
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
				"properties.sku.family":                                  {plugins.OneOfIgnoreCase("A")},
				"properties.sku.name":                                    {plugins.OneOfIgnoreCase("standard", "premium")},
				"properties.softDeleteRetentionInDays":                   {plugins.IntBetween(7, 90)},
				"properties.enablePurgeProtection":                       {purgeProtectionIsIrreversible},
				"properties.networkAcls.defaultAction":                   {plugins.OneOfIgnoreCase("Allow", "Deny")},
				"properties.networkAcls.bypass":                          {plugins.OneOfIgnoreCase("AzureServices", "None")},
				"properties.networkAcls.ipRules[].value":                 {plugins.IPv4OrCIDR},
				"properties.accessPolicies[].objectId":                   {plugins.UUID},
				"properties.accessPolicies[].permissions.keys[]":         {plugins.OneOfIgnoreCase(keyPermissions...)},
				"properties.accessPolicies[].permissions.secrets[]":      {plugins.OneOfIgnoreCase(secretPermissions...)},
				"properties.accessPolicies[].permissions.certificates[]": {plugins.OneOfIgnoreCase(certificatePermissions...)},
				"properties.accessPolicies[].permissions.storage[]":      {plugins.OneOfIgnoreCase(storagePermissions...)},
			},
			CustomizeDiff: retentionIsFixed,
			BeforePut:     keepAccessPolicies,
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

// purgeProtectionIsIrreversible rejects enablePurgeProtection = false: the API
// accepts only true or omission, on create as well as update.
var purgeProtectionIsIrreversible = plugins.CheckFunc(func(v any) error {
	if v == false {
		return fmt.Errorf("cannot be false: purge protection can only be enabled, and enabling it is irreversible; omit the property to leave it disabled")
	}
	return nil
})

const retentionPath = "properties.softDeleteRetentionInDays"

// retentionIsFixed rejects a planned change to softDeleteRetentionInDays after
// the configuration has set it. A vault created without the property also has a
// fixed retention (90 days) that the API refuses to change, but Prior does not
// carry it, so that case still fails at apply.
func retentionIsFixed(d plugins.Diff) plugins.DiffResult {
	prior, had := plugins.Value(d.Prior, retentionPath)
	planned, set := plugins.Value(d.Planned, retentionPath)
	if !had || prior == nil || !set || planned == nil || plugins.IsUnknown(planned) || reflect.DeepEqual(prior, planned) {
		return plugins.DiffResult{}
	}
	return plugins.DiffResult{Findings: []plugins.Finding{{
		Path:    retentionPath,
		Message: fmt.Sprintf("cannot change from %v to %v: the retention period is fixed once set; create a new vault to use a different period", prior, planned),
	}}}
}

// keepAccessPolicies sends accessPolicies when the configuration omits it,
// because the API rejects a PUT without the parameter even when the vault uses
// RBAC authorization. A new vault gets an empty list; an existing vault keeps
// the policies Azure reports, so policies managed outside this resource survive
// an update. Configure accessPolicies = [] to remove them.
func keepAccessPolicies(put *plugins.Put) {
	properties, ok := put.Body["properties"].(map[string]any)
	if !ok {
		return
	}
	if _, set := properties["accessPolicies"]; set {
		return
	}
	if remote, ok := plugins.Value(put.Remote, "properties.accessPolicies"); ok && remote != nil {
		properties["accessPolicies"] = remote
		return
	}
	properties["accessPolicies"] = []any{}
}
