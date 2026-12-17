package keyvault_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins/acceptance"
)

type M = acceptance.M

type omit struct{}

// omitted, as a value in vault's set, removes the property from the body.
var omitted = omit{}

// vault returns a vault body: valid properties with set applied. A nil value
// sets the property to an explicit null; omitted removes it.
func vault(set M) M {
	properties := M{
		"tenantId":                  acceptance.TenantID,
		"sku":                       M{"family": "A", "name": "standard"},
		"softDeleteRetentionInDays": 7,
		"accessPolicies":            []any{},
	}
	for k, v := range set {
		if v == omitted {
			delete(properties, k)
		} else {
			properties[k] = v
		}
	}
	return M{"properties": properties}
}

// policy is an access policy for the test client.
func policy(permissions M) M {
	return M{"tenantId": acceptance.TenantID, "objectId": acceptance.ObjectID, "permissions": permissions}
}

// networkAcls is a vault with network ACLs written differently from what
// Azure returns, set applied.
func networkAcls(set M) M {
	out := M{
		"defaultAction": "deny",
		"bypass":        "azureservices",
		"ipRules":       []any{M{"value": "203.0.113.4"}, M{"value": "198.51.100.0/24"}},
	}
	for k, v := range set {
		out[k] = v
	}
	return vault(M{"networkAcls": out})
}

// permissions is a vault with an access policy whose permissions are written
// differently from what Azure returns, set applied.
func permissions(set M) M {
	out := M{
		"keys":         []any{"list", "get"},
		"secrets":      []any{"list", "get"},
		"certificates": []any{"list", "get"},
		"storage":      []any{"list", "get"},
	}
	for k, v := range set {
		out[k] = v
	}
	return vault(M{"accessPolicies": []any{policy(out)}})
}

func acls(set M) M {
	out := M{"defaultAction": "Deny", "bypass": "AzureServices"}
	for k, v := range set {
		out[k] = v
	}
	return out
}

const subscriptionPath = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Network/virtualNetworks/vnet"

// subnetTemplate declares a virtual network of two subnets with the Key
// Vault service endpoint, for virtual network rules. The subnets are part of
// the network: as resources of their own, they would be deleted in parallel,
// which Azure refuses.
func subnetTemplate(d acceptance.Data) string {
	return `
resource "azapi_resource" "vnet" {
  type      = "Microsoft.Network/virtualNetworks@2024-05-01"
  parent_id = azapi_resource.resourceGroup.id
  name      = "acctestvnet-` + d.RandomString + `"
  location  = azapi_resource.resourceGroup.location
  body = {
    properties = {
      addressSpace = { addressPrefixes = ["10.0.0.0/16"] }
      subnets = [for i in range(2) : {
        name = "subnet${i}"
        properties = {
          addressPrefix    = "10.0.${i}.0/24"
          serviceEndpoints = [{ service = "Microsoft.KeyVault" }]
        }
      }]
    }
  }
}
`
}

func vaultsSuite() acceptance.Suite {
	return acceptance.Suite{
		Type:    "Microsoft.KeyVault/vaults",
		Fixture: acceptance.Fixture{Location: true},
		Gating:  vault(M{"enablePurgeProtection": false}),
		Cases: []acceptance.Case{
			{
				Name: "nameTooShort", Rules: []string{"validate:name"}, ResourceName: "kv",
				Script: acceptance.FlagsOnCreate(vault(nil), "characters long", acceptance.AzureRejects(`VaultNameNotValid`)),
			},
			{
				Name: "nameTooLong", Rules: []string{"validate:name"}, ResourceName: "acctest{rand}0123456789012",
				Script: acceptance.FlagsOnCreate(vault(nil), "characters long", acceptance.AzureRejects(`VaultNameNotValid`)),
			},
			{
				Name: "nameStartsWithDigit", Rules: []string{"validate:name"}, ResourceName: "1kv{rand}",
				Script: acceptance.FlagsOnCreate(vault(nil), "must start with a letter", acceptance.AzureRejects(`VaultNameNotValid`)),
			},
			{
				Name: "nameConsecutiveHyphens", Rules: []string{"validate:name"}, ResourceName: "kv--{rand}",
				Script: acceptance.FlagsOnCreate(vault(nil), "non-consecutive hyphens", acceptance.AzureRejects(`VaultNameNotValid`)),
			},
			{
				Name: "nameEndsWithHyphen", Rules: []string{"validate:name"}, ResourceName: "kv{rand}-",
				Script: acceptance.FlagsOnCreate(vault(nil), "end with a letter or digit", acceptance.AzureRejects(`VaultNameNotValid`)),
			},
			{
				Name: "skuFamilyUnknown", Rules: []string{"validate:properties.sku.family"},
				Script: acceptance.WarnsOnCreate(vault(M{"sku": M{"family": "B", "name": "standard"}}), `"B"`,
					acceptance.AzureRejects(`The key vault sku is invalid`)),
			},
			{
				Name: "retentionBelowRange", Rules: []string{"validate:properties.softDeleteRetentionInDays"},
				Script: acceptance.FlagsOnCreate(vault(M{"softDeleteRetentionInDays": 6}), "between 7 and 90",
					acceptance.AzureRejects(`must be greater or equal than '7' but less or equal than '90'`)),
			},
			{
				Name: "retentionAboveRange", Rules: []string{"validate:properties.softDeleteRetentionInDays"},
				Script: acceptance.FlagsOnCreate(vault(M{"softDeleteRetentionInDays": 91}), "between 7 and 90",
					acceptance.AzureRejects(`must be greater or equal than '7' but less or equal than '90'`)),
			},
			{
				Name: "purgeProtectionFalse", Rules: []string{"validate:properties.enablePurgeProtection"},
				Script: acceptance.FlagsOnCreate(vault(M{"enablePurgeProtection": false}), "purge protection can only be enabled",
					acceptance.AzureRejects(`enablePurgeProtection.{0,4} cannot be set to false`)),
			},
			{
				Name: "defaultActionUnknown", Rules: []string{"validate:properties.networkAcls.defaultAction"},
				Script: acceptance.WarnsOnCreate(vault(M{"networkAcls": acls(M{"defaultAction": "Block"})}), `"Block"`,
					acceptance.AzureRejects(`Invalid value of properties.networkAcls.defaultAction`)),
			},
			{
				Name: "bypassUnknown", Rules: []string{"validate:properties.networkAcls.bypass"},
				Script: acceptance.WarnsOnCreate(vault(M{"networkAcls": acls(M{"bypass": "Everything"})}), `"Everything"`,
					acceptance.AzureRejects(`Invalid value of properties.networkAcls.bypass`)),
			},
			{
				Name: "ipRulePrivate", Rules: []string{"validate:properties.networkAcls.ipRules[].value"},
				Script: acceptance.FlagsOnCreate(vault(M{"networkAcls": acls(M{"ipRules": []any{M{"value": "10.0.0.0/24"}}})}), "private",
					acceptance.AzureRejects(`ipRules\[0\].value: 10.0.0.0/24 belongs to forbidden range`)),
			},
			{
				Name: "ipRuleIPv6", Rules: []string{"validate:properties.networkAcls.ipRules[].value"},
				Script: acceptance.FlagsOnCreate(vault(M{"networkAcls": acls(M{"ipRules": []any{M{"value": "2001:db8::/32"}}})}), "IPv4",
					acceptance.AzureRejects(`Invalid IPv4 address`)),
			},
			{
				Name: "virtualNetworkRuleNotSubnet", Rules: []string{"validate:properties.networkAcls.virtualNetworkRules[].id"},
				Script: acceptance.FlagsOnCreate(vault(M{"networkAcls": acls(M{"virtualNetworkRules": []any{M{"id": subscriptionPath}}})}),
					"Microsoft.Network/virtualNetworks/subnets", acceptance.AzureRejects(`Invalid value found at properties.networkAcls.virtualNetworkRules\[0\].id`)),
			},
			{
				Name: "tooManyAccessPolicies", Rules: []string{"validate:properties.accessPolicies"},
				Script: acceptance.FlagsOnCreate(vault(M{"accessPolicies": policies(1025)}), "1024",
					acceptance.AzureRejects(`maximum number of access policy entries is 1024`)),
			},
			{
				Name: "objectIDNotUUID", Rules: []string{"validate:properties.accessPolicies[].objectId"},
				Script: acceptance.FlagsOnCreate(vault(M{"accessPolicies": []any{M{
					"tenantId": acceptance.TenantID, "objectId": "my-app", "permissions": M{"keys": []any{"Get"}},
				}}}), "UUID", acceptance.AzureRejects(`Invalid value found at accessPolicies\[0\].ObjectId`)),
			},
			{
				Name: "keyPermissionUnknown", Rules: []string{"validate:properties.accessPolicies[].permissions.keys[]"},
				Script: acceptance.WarnsOnCreate(vault(M{"accessPolicies": []any{policy(M{"keys": []any{"Get", "Fly"}})}}), `"Fly"`,
					acceptance.AzureRejects(`invalid value was provided for 'accessPolicies\[0\].Permissions.keys'`)),
			},
			{
				Name: "secretPermissionUnknown", Rules: []string{"validate:properties.accessPolicies[].permissions.secrets[]"},
				Script: acceptance.WarnsOnCreate(vault(M{"accessPolicies": []any{policy(M{"secrets": []any{"Fly"}})}}), `"Fly"`,
					acceptance.AzureRejects(`invalid value was provided for 'accessPolicies\[0\].Permissions.secrets'`)),
			},
			{
				Name: "certificatePermissionUnknown", Rules: []string{"validate:properties.accessPolicies[].permissions.certificates[]"},
				Script: acceptance.WarnsOnCreate(vault(M{"accessPolicies": []any{policy(M{"certificates": []any{"Fly"}})}}), `"Fly"`,
					acceptance.AzureRejects(`invalid value was provided for 'accessPolicies\[0\].Permissions.certificates'`)),
			},
			{
				Name: "storagePermissionUnknown", Rules: []string{"validate:properties.accessPolicies[].permissions.storage[]"},
				Script: acceptance.WarnsOnCreate(vault(M{"accessPolicies": []any{policy(M{"storage": []any{"Fly"}})}}), `"Fly"`,
					acceptance.AzureRejects(`invalid value was provided for 'accessPolicies\[0\].Permissions.storage'`)),
			},
			{
				Name: "rbacIgnoresAccessPolicies", Rules: []string{"requirement:properties.accessPolicies"},
				Script: acceptance.WarnsOnCreate(vault(M{
					"enableRbacAuthorization": true,
					"accessPolicies":          []any{policy(M{"keys": []any{"Get"}})},
				}), "is ignored by Azure", acceptance.NoEvidence("Azure stores the policies and returns them; it only stops enforcing them")),
			},
			{
				Name: "retentionIsFixed", Rules: []string{"transition:properties.softDeleteRetentionInDays"},
				Script: acceptance.RejectsChange(vault(nil), vault(M{"softDeleteRetentionInDays": 30}), "cannot change from 7 to 30",
					acceptance.AzureRejects(`"softDeleteRetentionInDays\\" has been set already and it can't be modified`)),
			},
			{
				Name: "createSendsAccessPolicies", Rules: []string{"required_on_create:properties.accessPolicies"},
				Script: acceptance.SendsOnCreate(vault(M{"accessPolicies": omitted}), acceptance.AzureRejects(`The parameter accessPolicies is not specified`),
					acceptance.RemoteLen("properties.accessPolicies", 0)),
			},
			{
				// Azure does not require the list of an RBAC vault, and stores
				// the empty list the rule sends: the edit changes nothing.
				Name: "rbacCreateSendsAccessPolicies", Rules: []string{"required_on_create:properties.accessPolicies"},
				Script: acceptance.SendsOnCreate(vault(M{"enableRbacAuthorization": true, "accessPolicies": omitted}),
					acceptance.AzureAccepts(acceptance.RemoteLen("properties.accessPolicies", 0)),
					acceptance.RemoteLen("properties.accessPolicies", 0), acceptance.Remote("properties.enableRbacAuthorization", true)),
			},
			{
				Name: "createSendsNullAccessPolicies", Rules: []string{"required_on_create:properties.accessPolicies"},
				Script: acceptance.SendsOnCreate(vault(M{"accessPolicies": nil}), acceptance.AzureRejects(`The parameter accessPolicies is not specified`),
					acceptance.RemoteLen("properties.accessPolicies", 0)).NullShowsDiff(),
			},
			{
				Name: "updatePreservesAccessPolicies", Rules: []string{"preserve_children:properties.accessPolicies"},
				Script: acceptance.Preserves(
					vault(M{"accessPolicies": []any{policy(M{"keys": []any{"Get"}})}, "enabledForDeployment": false}),
					// Azure ignores an update sent with createMode recover, so
					// enabledForDeployment shows the update omits it.
					vault(M{"accessPolicies": omitted, "enabledForDeployment": true, "createMode": "recover"}),
					acceptance.AzureRejects(`The parameter accessPolicies is not specified`),
					acceptance.RemoteLen("properties.accessPolicies", 1),
					acceptance.Remote("properties.accessPolicies[0].tenantId", acceptance.TenantID),
					acceptance.Remote("properties.accessPolicies[0].objectId", acceptance.ObjectID),
					acceptance.Remote("properties.accessPolicies[0].permissions", M{"keys": []any{"Get"}}),
					acceptance.Remote("properties.enabledForDeployment", true),
				),
			},
			{
				Name: "updatePreservesNullAccessPolicies", Rules: []string{"preserve_children:properties.accessPolicies"},
				Script: acceptance.Preserves(
					vault(M{"accessPolicies": []any{policy(M{"keys": []any{"Get"}})}, "enabledForDeployment": false}),
					vault(M{"accessPolicies": nil, "enabledForDeployment": true}),
					acceptance.AzureRejects(`The parameter accessPolicies is not specified`),
					acceptance.RemoteLen("properties.accessPolicies", 1),
					acceptance.Remote("properties.accessPolicies[0].objectId", acceptance.ObjectID),
					acceptance.Remote("properties.enabledForDeployment", true),
				).NullShowsDiff(),
			},
			{
				Name: "updateOmitsCreateMode", Rules: []string{"omit_on_update:properties.createMode"},
				Script: acceptance.Omits(
					vault(M{"enabledForDeployment": false}),
					vault(M{"createMode": "recover", "enabledForDeployment": true}),
					acceptance.AzureIgnores(acceptance.Remote("properties.enabledForDeployment", false)),
					acceptance.Remote("properties.enabledForDeployment", true),
				),
			},
			{
				// Azure returns no createMode, so the null leaves no diff.
				Name: "updateOmitsNullCreateMode", Rules: []string{"omit_on_update:properties.createMode"},
				Script: acceptance.Omits(
					vault(M{"enabledForDeployment": false}),
					vault(M{"createMode": nil, "enabledForDeployment": true}),
					acceptance.AzureAccepts(acceptance.Remote("properties.enabledForDeployment", true)),
					acceptance.Remote("properties.enabledForDeployment", true),
				),
			},
			{
				// Azure returns sku.name as written, so another client's
				// "Standard" stays "Standard".
				Name: "skuNameCasing", Rules: []string{"equivalent:properties.sku.name"},
				Script: acceptance.NoDiff(vault(M{"sku": M{"family": "A", "name": "Standard"}}), vault(nil),
					acceptance.Changes{"equivalent:properties.sku.name": vault(M{"sku": M{"family": "A", "name": "premium"}})},
					acceptance.Remote("properties.sku.name", "Standard")),
			},
			{
				Name: "networkAclsWrittenDifferently",
				Rules: []string{
					"equivalent:properties.networkAcls.defaultAction",
					"equivalent:properties.networkAcls.bypass",
					"equivalent:properties.networkAcls.ipRules[].value",
				},
				Script: acceptance.NoDrift(
					networkAcls(nil),
					acceptance.Changes{
						"equivalent:properties.networkAcls.defaultAction":   networkAcls(M{"defaultAction": "allow"}),
						"equivalent:properties.networkAcls.bypass":          networkAcls(M{"bypass": "none"}),
						"equivalent:properties.networkAcls.ipRules[].value": networkAcls(M{"ipRules": []any{M{"value": "203.0.113.5"}, M{"value": "198.51.100.0/24"}}}),
					},
					acceptance.Remote("properties.networkAcls.defaultAction", "Deny"),
					acceptance.Remote("properties.networkAcls.bypass", "AzureServices"),
					acceptance.Remote("properties.networkAcls.ipRules", []any{M{"value": "203.0.113.4/32"}, M{"value": "198.51.100.0/24"}}),
				),
			},
			{
				// Azure keeps the order written, so a reordered configuration
				// would otherwise update the vault.
				Name: "ipRulesReordered", Rules: []string{"list_keys:properties.networkAcls.ipRules"},
				Script: acceptance.NoDiff(
					vault(M{"networkAcls": acls(M{"ipRules": []any{M{"value": "203.0.113.4/32"}, M{"value": "198.51.100.0/24"}}})}),
					vault(M{"networkAcls": acls(M{"ipRules": []any{M{"value": "198.51.100.0/24"}, M{"value": "203.0.113.4/32"}}})}),
					acceptance.Changes{"list_keys:properties.networkAcls.ipRules": vault(M{"networkAcls": acls(M{"ipRules": []any{M{"value": "198.51.100.0/24"}, M{"value": "203.0.113.5/32"}}})})},
					acceptance.Remote("properties.networkAcls.ipRules", []any{M{"value": "203.0.113.4/32"}, M{"value": "198.51.100.0/24"}}),
				),
			},
			{
				Name:     "virtualNetworkRulesWrittenDifferently",
				Template: subnetTemplate,
				Rules:    []string{"equivalent:properties.networkAcls.virtualNetworkRules[].id"},
				Script: acceptance.NoDrift(
					vault(M{"networkAcls": acls(M{"virtualNetworkRules": []any{subnetRule("upper", 0)}})}),
					acceptance.Changes{"equivalent:properties.networkAcls.virtualNetworkRules[].id": vault(M{"networkAcls": acls(M{"virtualNetworkRules": []any{subnetRule("upper", 1)}})})},
					acceptance.Remote("properties.networkAcls.virtualNetworkRules", []any{subnetRule("lower", 0)}),
				),
			},
			{
				Name:     "virtualNetworkRulesReordered",
				Template: subnetTemplate,
				Rules:    []string{"list_keys:properties.networkAcls.virtualNetworkRules"},
				Script: acceptance.NoDiff(
					vault(M{"networkAcls": acls(M{"virtualNetworkRules": []any{subnetRule("lower", 0), subnetRule("lower", 1)}})}),
					vault(M{"networkAcls": acls(M{"virtualNetworkRules": []any{subnetRule("lower", 1), subnetRule("lower", 0)}})}),
					acceptance.Changes{"list_keys:properties.networkAcls.virtualNetworkRules": vault(M{"networkAcls": acls(M{"virtualNetworkRules": []any{subnetRule("lower", 1)}})})},
					acceptance.Remote("properties.networkAcls.virtualNetworkRules", []any{subnetRule("lower", 0), subnetRule("lower", 1)}),
				),
			},
			{
				// Azure returns permissions as written, in the order written.
				Name: "permissionsWrittenDifferently",
				Rules: []string{
					"equivalent:properties.accessPolicies[].permissions.keys",
					"equivalent:properties.accessPolicies[].permissions.secrets",
					"equivalent:properties.accessPolicies[].permissions.certificates",
					"equivalent:properties.accessPolicies[].permissions.storage",
				},
				Script: acceptance.NoDiff(
					vault(M{"accessPolicies": []any{policy(M{
						"keys":         []any{"Get", "List"},
						"secrets":      []any{"Get", "List"},
						"certificates": []any{"Get", "List"},
						"storage":      []any{"Get", "List"},
					})}}),
					permissions(nil),
					acceptance.Changes{
						"equivalent:properties.accessPolicies[].permissions.keys":         permissions(M{"keys": []any{"get"}}),
						"equivalent:properties.accessPolicies[].permissions.secrets":      permissions(M{"secrets": []any{"get"}}),
						"equivalent:properties.accessPolicies[].permissions.certificates": permissions(M{"certificates": []any{"get"}}),
						"equivalent:properties.accessPolicies[].permissions.storage":      permissions(M{"storage": []any{"get"}}),
					},
					acceptance.Remote("properties.accessPolicies[0].permissions.keys", []any{"Get", "List"}),
					acceptance.Remote("properties.accessPolicies[0].permissions.storage", []any{"Get", "List"}),
				),
			},
		},
	}
}

// subnetRule is a virtual network rule for subnet i of the template, its ID
// passed through the Terraform function fn ("upper" or "lower"). The ID is
// built from values known at plan time, as the vnet's id is known only after
// apply.
func subnetRule(fn string, i int) M {
	id := fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/acctestRG-plugin-1234567890/providers/Microsoft.Network/virtualNetworks/acctestvnet-offln/subnets/subnet%d", i)
	if fn == "upper" {
		id = strings.ToUpper(id)
	} else {
		id = strings.ToLower(id)
	}
	return M{
		"id": acceptance.Expr(fmt.Sprintf(`%s("/subscriptions/${data.azapi_client_config.current.subscription_id}/resourceGroups/${azapi_resource.resourceGroup.name}`+
			`/providers/Microsoft.Network/virtualNetworks/${azapi_resource.vnet.name}/subnets/subnet%d")`, fn, i), id),
		"ignoreMissingVnetServiceEndpoint": false,
	}
}

func policies(n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = policy(M{"keys": []any{"Get"}})
	}
	return out
}

func TestAccVaults(t *testing.T) {
	acceptance.Run(t, vaultsSuite())
}
