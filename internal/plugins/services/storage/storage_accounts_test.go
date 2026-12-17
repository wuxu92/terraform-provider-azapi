package storage_test

import (
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/acceptance"
)

type M = acceptance.M

// identity is the user-assigned identity of identityTemplate, its ID put
// together from what Terraform knows at plan time, so that the rules see it.
var identity = acceptance.Expr(`"/subscriptions/${data.azapi_client_config.current.subscription_id}/resourceGroups/${azapi_resource.resourceGroup.name}`+
	`/providers/Microsoft.ManagedIdentity/userAssignedIdentities/${azapi_resource.identity.name}"`, identityID)

// identityTemplate declares a user-assigned identity.
func identityTemplate(d acceptance.Data) string {
	return `
resource "azapi_resource" "identity" {
  type      = "Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31"
  parent_id = azapi_resource.resourceGroup.id
  name      = "acctestid-` + d.RandomString + `"
  location  = azapi_resource.resourceGroup.location
}
`
}

// cmkTemplate declares what a customer-managed key needs: identityTemplate,
// a vault the identity can use keys of, and the key "key". Azure keeps the vault,
// which has purge protection, soft-deleted for 7 days.
func cmkTemplate(d acceptance.Data) string {
	return identityTemplate(d) + `
resource "azapi_resource" "vault" {
  type                      = "Microsoft.KeyVault/vaults@2023-07-01"
  parent_id                 = azapi_resource.resourceGroup.id
  name                      = "acctestkv-` + d.RandomString + `"
  location                  = azapi_resource.resourceGroup.location
  body = {
    properties = {
      tenantId                  = data.azapi_client_config.current.tenant_id
      sku                       = { family = "A", name = "standard" }
      enablePurgeProtection     = true
      softDeleteRetentionInDays = 7
      accessPolicies = [{
        tenantId    = data.azapi_client_config.current.tenant_id
        objectId    = azapi_resource.identity.output.properties.principalId
        permissions = { keys = ["get", "wrapKey", "unwrapKey"] }
      }]
    }
  }
}

# Azure does not delete keys: the resource group takes the key with it.
resource "azapi_resource_action" "key" {
  type        = "Microsoft.KeyVault/vaults/keys@2023-07-01"
  resource_id = "${azapi_resource.vault.id}/keys/key"
  method      = "PUT"
  body = {
    properties = { kty = "RSA", keySize = 2048 }
  }
}
`
}

// cmkUnreachable is what Azure answers a customer-managed key at an http
// vault URI: it cannot reach the key, and says so in no fixed way.
const cmkUnreachable = `ServiceUnavailable|AadClientCredentialsGrantFailure`

// accountInvalid is the evidence of offline cases, which never reach Azure:
// any refusal of an account request.
const accountInvalid = `BadRequest|InvalidRequestPropertyValue|InvalidValuesForRequestParameters|InvalidParameter|` +
	`FeatureNotSupported|AccountPropertyCannotBeUpdated|AccountPropertyCannotBeSet|InvalidAccountType|` +
	`AccountTypeNotSupported|ValueNotAllowed|InvalidRequestContent|OperationNotAllowed|LinkedInvalidPropertyId`

const (
	subnetID   = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Network/virtualNetworks/vnet/subnets/default"
	identityID = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.ManagedIdentity/userAssignedIdentities/id"
)

// account is a StorageV2 Standard_LRS account body with properties.
func account(properties M) M {
	return M{"properties": properties}
}

// accountOf is an account body of kind and SKU with properties.
func accountOf(kind, sku string, properties M) M {
	return M{"kind": kind, "sku": M{"name": sku}, "properties": properties}
}

func acls(set M) M {
	out := M{"defaultAction": "Deny"}
	for k, v := range set {
		out[k] = v
	}
	return out
}

func encryption(services M, set M) M {
	out := M{"keySource": "Microsoft.Storage", "services": services}
	for k, v := range set {
		out[k] = v
	}
	return out
}

// edge is an account body in the Azure Extended Zone name.
func edge(name string) M {
	return M{"extendedLocation": M{"type": "EdgeZone", "name": name}, "properties": M{}}
}

func immutability(state any) M {
	policy := M{"immutabilityPeriodSinceCreationInDays": 1}
	if state != nil {
		policy["state"] = state
	}
	return M{"enabled": true, "immutabilityPolicy": policy}
}

// warns is a case for a warning on create, with what Azure does without it:
// for a KnownValues check, Azure rejects a value its API definition does not
// list.
func warns(name, rule string, body M, value string, ev acceptance.Evidence) acceptance.Case {
	return acceptance.Case{
		Name: name, Rules: []string{rule},
		Script: acceptance.WarnsOnCreate(body, value, ev),
	}
}

// flags is a case for an error on create, with what Azure does without it.
func flags(name string, rules []string, body M, expect string, ev acceptance.Evidence) acceptance.Case {
	return acceptance.Case{Name: name, Rules: rules, Script: acceptance.FlagsOnCreate(body, expect, ev)}
}

// readOnly is what Azure answers an update of a property it sets only on
// create.
func readOnly(property string) acceptance.Evidence {
	return acceptance.AzureRejects(`The property '` + property + `' was specified in the input, but it cannot be updated as it is read-only`)
}

// keepsDefault is a case for a Defaults entry: setting the default Azure
// already has is not a change. The access tier changes too, as azapi plans
// no update for a body that only adds what Azure already returns.
func keepsDefault(name, rule, property string, value any) acceptance.Case {
	return acceptance.Case{
		Name: name, Rules: []string{rule},
		Script: acceptance.KeepsInPlace(account(M{"accessTier": "Hot"}), account(M{"accessTier": "Cool", property: value})),
	}
}

func storageAccountsSuite() acceptance.Suite {
	ad := func(set M) M {
		return account(M{"azureFilesIdentityBasedAuthentication": set})
	}
	cases := []acceptance.Case{
		// Validate.
		flags("ipRulePrivate", []string{"validate:properties.networkAcls.ipRules[].value"},
			account(M{"networkAcls": acls(M{"ipRules": []any{M{"value": "10.0.0.1"}}})}), "private", acceptance.AzureRejects(`Values for request parameters are invalid: networkAcls\.ipRule\[\*\]\.value`)),
		flags("ipRulePrefixTooLong", []string{"validate:properties.networkAcls.ipRules[].value"},
			account(M{"networkAcls": acls(M{"ipRules": []any{M{"value": "203.0.113.0/31"}}})}), "/30", acceptance.AzureRejects(`Values for request parameters are invalid: networkAcls\.ipRule\[\*\]\.value`)),
		flags("virtualNetworkRuleNotSubnet", []string{"validate:properties.networkAcls.virtualNetworkRules[].id"},
			account(M{"networkAcls": acls(M{"virtualNetworkRules": []any{M{"id": identityID}}})}), "Microsoft.Network/virtualNetworks/subnets", acceptance.AzureRejects(`Values for request parameters are invalid: networkAcls\.virtualNetworkRules\[\*\]\.id`)),
		flags("resourceAccessRuleNotResourceID", []string{"validate:properties.networkAcls.resourceAccessRules[].resourceId"},
			account(M{"networkAcls": acls(M{"resourceAccessRules": []any{M{
				"tenantId": acceptance.TenantID, "resourceId": "not-an-id",
			}}})}), "resource ID", acceptance.AzureRejects(`Values for request parameters are invalid: networkAcls\.resourceAccessRules\[\*\]\.resourceId`)),
		warns("resourceAccessRuleTenantNotUUID", "validate:properties.networkAcls.resourceAccessRules[].tenantId",
			account(M{"networkAcls": acls(M{"resourceAccessRules": []any{M{"tenantId": "contoso", "resourceId": acceptance.Expr(
				`"/subscriptions/${data.azapi_client_config.current.subscription_id}/resourceGroups/${azapi_resource.resourceGroup.name}/providers/Microsoft.Synapse/workspaces/ws"`,
				"/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/acctestRG-plugin-1234567890/providers/Microsoft.Synapse/workspaces/ws")}}})}),
			"UUID", acceptance.AzureAccepts(acceptance.Remote("properties.networkAcls.resourceAccessRules[0].tenantId", "contoso"))),
		{
			// The account has a user-assigned identity, so the requirement on
			// identity.type holds and Azure sees only the wrong resource ID.
			Name: "encryptionIdentityNotUserAssigned", Rules: []string{"validate:properties.encryption.identity.userAssignedIdentity"},
			Template: identityTemplate,
			Script: acceptance.FlagsOnCreate(M{
				"identity":   M{"type": "UserAssigned", "userAssignedIdentities": acceptance.Expr("{ ("+identity.Expr+") = {} }", M{identityID: M{}})},
				"properties": M{"encryption": encryption(nil, M{"identity": M{"userAssignedIdentity": subnetID}})},
			},
				"Microsoft.ManagedIdentity/userAssignedIdentities",
				acceptance.AzureRejects(`Values for request parameters are invalid: encryption\.identity\.userAssignedIdentity`)),
		},
		{
			// The same account at the https URI of the vault takes the key.
			Name: "keyVaultURINotHTTPS", Rules: []string{"validate:properties.encryption.keyvaultproperties.keyvaulturi"},
			Template: cmkTemplate, Expensive: true,
			Script: acceptance.FlagsOnCreate(M{
				"identity": M{"type": "UserAssigned", "userAssignedIdentities": acceptance.Expr("{ ("+identity.Expr+") = {} }", M{identityID: M{}})},
				"properties": M{"encryption": encryption(nil, M{
					"keySource": "Microsoft.Keyvault",
					"keyvaultproperties": M{"keyname": acceptance.Expr(`trimprefix(azapi_resource_action.key.resource_id, "${azapi_resource.vault.id}/keys/")`, plugins.Unknown), "keyvaulturi": acceptance.Expr(
						`"http://${azapi_resource.vault.name}.vault.azure.net"`, "http://acctestkv-offln.vault.azure.net")},
					"identity": M{"userAssignedIdentity": identity},
				})},
			}, "https", acceptance.AzureRejects(cmkUnreachable)),
		},
		warns("domainGUIDNotUUID", "validate:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainGuid",
			ad(M{"directoryServiceOptions": "None", "activeDirectoryProperties": M{
				"domainName": "contoso.com", "domainGuid": "contoso", "netBiosDomainName": "contoso", "forestName": "contoso.com",
				"domainSid": "S-1-5-21-1-2-3", "azureStorageSid": "S-1-5-21-1-2-3-4",
			}}), "UUID", acceptance.AzureAccepts(acceptance.Remote("properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainGuid", "contoso"))),
		warns("kindUnknown", "validate:kind", accountOf("StorageV3", "Standard_LRS", M{}), "StorageV3", acceptance.AzureRejects(`Account property kind is invalid for the request`)),
		warns("skuUnknown", "validate:sku.name", accountOf("StorageV2", "Standard_XRS", M{}), "Standard_XRS", acceptance.AzureRejects(`AccountType Standard_XRS is invalid`)),
		warns("allowedCopyScopeUnknown", "validate:properties.allowedCopyScope", account(M{"allowedCopyScope": "Anywhere"}), "Anywhere", acceptance.AzureRejects(`The value 'Anywhere' is not allowed for property AllowedCopyScope`)),
		warns("dnsEndpointTypeUnknown", "validate:properties.dnsEndpointType", account(M{"dnsEndpointType": "Custom"}), "Custom", acceptance.AzureRejects(`The value 'Custom' is not allowed for property DnsEndpointType`)),
		warns("minimumTLSVersionUnknown", "validate:properties.minimumTlsVersion", account(M{"minimumTlsVersion": "TLS1_9"}), "TLS1_9", acceptance.AzureRejects(`The value 'TLS1_9' is not allowed for property MinimumTlsVersion`)),
		warns("bypassUnknown", "validate:properties.networkAcls.bypass",
			account(M{"networkAcls": acls(M{"bypass": "AzureServices, Everything"})}), "AzureServices, Everything", acceptance.AzureRejects(`RequestIsNotValidJson`)),
		warns("publicNetworkAccessUnknown", "validate:properties.publicNetworkAccess", account(M{"publicNetworkAccess": "Sometimes"}), "Sometimes", acceptance.AzureRejects(`The value 'Sometimes' is not allowed for property PublicNetworkAccess`)),
		warns("routingChoiceUnknown", "validate:properties.routingPreference.routingChoice",
			account(M{"routingPreference": M{"routingChoice": "Scenic"}}), "Scenic", acceptance.AzureRejects(`The value 'Scenic' is not allowed for property RoutingChoices`)),
		warns("sasExpirationActionUnknown", "validate:properties.sasPolicy.expirationAction",
			account(M{"sasPolicy": M{"sasExpirationPeriod": "1.00:00:00", "expirationAction": "Explode"}}), "Explode", acceptance.AzureRejects(`Values for request parameters are invalid: sasPolicy\.expirationAction`)),
		warns("queueKeyTypeUnknown", "validate:properties.encryption.services.queue.keyType",
			account(M{"encryption": encryption(M{"queue": M{"keyType": "Tenant"}}, nil)}), "Tenant", acceptance.AzureRejects(`RequestIsNotValidJson`)),
		warns("tableKeyTypeUnknown", "validate:properties.encryption.services.table.keyType",
			account(M{"encryption": encryption(M{"table": M{"keyType": "Tenant"}}, nil)}), "Tenant", acceptance.AzureRejects(`RequestIsNotValidJson`)),
		{
			// On create the first-set transition rejects every state but
			// Disabled and Unlocked.
			Name: "immutabilityStateUnknown", Rules: []string{"validate:properties.immutableStorageWithVersioning.immutabilityPolicy.state"},
			Script: acceptance.WarnsOnChange(account(M{"immutableStorageWithVersioning": immutability("Unlocked")}),
				account(M{"immutableStorageWithVersioning": immutability("Frozen")}), "Frozen",
				acceptance.AzureRejects(`The value 'Frozen' is not allowed for property ImmutabilityPolicyState`)),
		},
		warns("defaultSharePermissionUnknown", "validate:properties.azureFilesIdentityBasedAuthentication.defaultSharePermission",
			ad(M{"directoryServiceOptions": "None", "defaultSharePermission": "Everything"}), "Everything", acceptance.AzureRejects(`The value 'Everything' is not allowed for property DefaultSharePermission`)),
		warns("directoryServiceOptionsUnknown", "validate:properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions",
			ad(M{"directoryServiceOptions": "LDAP"}), "LDAP", acceptance.AzureRejects(`The value 'LDAP' is not allowed for property DirectoryServiceOptions`)),

		// Defaults: setting the value Azure has when omitted is not a change.
		keepsDefault("dnsEndpointTypeDefault", "force_new:properties.dnsEndpointType", "dnsEndpointType", "Standard"),
		keepsDefault("isHnsEnabledDefault", "force_new:properties.isHnsEnabled", "isHnsEnabled", false),
		keepsDefault("isNfsV3EnabledDefault", "force_new:properties.isNfsV3Enabled", "isNfsV3Enabled", false),
		{
			Name: "requireInfrastructureEncryptionDefault", Rules: []string{"force_new:properties.encryption.requireInfrastructureEncryption"},
			Script: acceptance.KeepsInPlace(account(M{"accessTier": "Hot", "encryption": encryption(nil, nil)}),
				account(M{"accessTier": "Cool", "encryption": encryption(nil, M{"requireInfrastructureEncryption": false})})),
		},
		{
			Name: "queueKeyTypeDefault", Rules: []string{"force_new:properties.encryption.services.queue.keyType"},
			Script: acceptance.KeepsInPlace(account(M{"encryption": encryption(nil, nil)}),
				account(M{"encryption": encryption(M{"queue": M{"keyType": "Service"}}, nil)})),
		},
		{
			Name: "tableKeyTypeDefault", Rules: []string{"force_new:properties.encryption.services.table.keyType"},
			Script: acceptance.KeepsInPlace(account(M{"encryption": encryption(nil, nil)}),
				account(M{"encryption": encryption(M{"table": M{"keyType": "Service"}}, nil)})),
		},

		// ForceNew.
		{
			Name: "isHnsEnabledReplaces", Rules: []string{"force_new:properties.isHnsEnabled"},
			Script: acceptance.ReplacesOnChange(account(M{"isHnsEnabled": false}), account(M{"isHnsEnabled": true}),
				readOnly("isHnsEnabled")),
		},
		{
			Name: "isNfsV3EnabledReplaces", Rules: []string{"force_new:properties.isNfsV3Enabled"},
			Script: acceptance.ReplacesOnChange(
				account(M{"isHnsEnabled": true, "supportsHttpsTrafficOnly": false, "networkAcls": acls(nil)}),
				account(M{"isHnsEnabled": true, "supportsHttpsTrafficOnly": false, "networkAcls": acls(nil), "isNfsV3Enabled": true}),
				acceptance.AzureRejects(`The value 'True' is not allowed for property isNfsv3Enabled`)),
		},
		{
			Name: "dnsEndpointTypeReplaces", Rules: []string{"force_new:properties.dnsEndpointType"},
			Script: acceptance.ReplacesOnChange(account(M{}), account(M{"dnsEndpointType": "AzureDnsZone"}),
				acceptance.AzureRejects(`The value 'AzureDnsZone' is not allowed for property dnsEndpointType`)),
		},
		{
			// Without the replacement, the update sends the changed value, as
			// omit_on_update omits only an unchanged one, and Azure rejects it.
			Name: "requireInfrastructureEncryptionReplaces", Rules: []string{"force_new:properties.encryption.requireInfrastructureEncryption"},
			Script: acceptance.ReplacesOnChange(account(M{"encryption": encryption(nil, nil)}),
				account(M{"encryption": encryption(nil, M{"requireInfrastructureEncryption": true})}),
				readOnly("requireInfrastructureEncryption")),
		},
		{
			// Azure keeps the value an update omits, so setting it once the
			// configuration no longer has it still replaces: the rule reads
			// the value Azure has, not the default.
			Name: "requireInfrastructureEncryptionKeptReplaces", Rules: []string{"force_new:properties.encryption.requireInfrastructureEncryption"},
			Script: acceptance.ReplacesOnChange(
				account(M{"accessTier": "Hot", "encryption": encryption(nil, M{"requireInfrastructureEncryption": true})}),
				account(M{"accessTier": "Cool", "encryption": encryption(nil, M{"requireInfrastructureEncryption": false})}),
				readOnly("requireInfrastructureEncryption"),
			).Through(account(M{"accessTier": "Cool", "encryption": encryption(nil, nil)}),
				acceptance.Remote("properties.encryption.requireInfrastructureEncryption", true),
				acceptance.Remote("properties.accessTier", "Cool")),
		},
		{
			Name: "queueKeyTypeReplaces", Rules: []string{"force_new:properties.encryption.services.queue.keyType"},
			Script: acceptance.ReplacesOnChange(account(M{"encryption": encryption(nil, nil)}),
				account(M{"encryption": encryption(M{"queue": M{"keyType": "Account"}}, nil)}),
				readOnly("keyType")),
		},
		{
			Name: "tableKeyTypeReplaces", Rules: []string{"force_new:properties.encryption.services.table.keyType"},
			Script: acceptance.ReplacesOnChange(account(M{"encryption": encryption(nil, nil)}),
				account(M{"encryption": encryption(M{"table": M{"keyType": "Account"}}, nil)}),
				readOnly("keyType")),
		},
		{
			Name: "extendedLocationReplaces", Rules: []string{"force_new:extendedLocation.name"},
			Offline: acceptance.OfflineRegistration,
			Script: acceptance.ReplacesOnChange(
				edge("losangeles"), edge("attatlanta1"),
				acceptance.AzureRejects(accountInvalid)),
		},

		// Requirements.
		flags("accessTierOnBlockBlobStorage", []string{"requirement:properties.accessTier"},
			accountOf("BlockBlobStorage", "Premium_LRS", M{"accessTier": "Hot"}), `"BlockBlobStorage"`, acceptance.AzureRejects(`Values for request parameters are invalid: properties\.accessTier`)),
		flags("hnsOnFileStorage", []string{"requirement:properties.isHnsEnabled"},
			accountOf("FileStorage", "Premium_LRS", M{"isHnsEnabled": true}), `"FileStorage"`, acceptance.AzureRejects(`The value 'True' is not allowed for property isHnsEnabled`)),
		flags("nfsWithoutHns", []string{"requirement:properties.isNfsV3Enabled:hns"},
			account(M{"isNfsV3Enabled": true, "supportsHttpsTrafficOnly": false, "networkAcls": acls(nil)}), "isHnsEnabled", acceptance.AzureRejects(`The value 'True' is not allowed for property isNfsv3Enabled`)),
		flags("nfsOnPremiumStorageV2", []string{"requirement:properties.isNfsV3Enabled:account"},
			accountOf("StorageV2", "Premium_LRS", M{"isHnsEnabled": true, "isNfsV3Enabled": true, "supportsHttpsTrafficOnly": false, "networkAcls": acls(nil)}),
			"Premium_LRS StorageV2", acceptance.AzureRejects(`The value 'True' is not allowed for property isHnsEnabled`)),
		flags("extendedGroupsWithoutNfs", []string{"requirement:properties.enableExtendedGroups:nfs"},
			account(M{"enableExtendedGroups": true, "supportsHttpsTrafficOnly": false}), "isNfsV3Enabled", acceptance.AzureRejects(`The value 'True' is not allowed for property enableExtendedGroups`)),
		warns("extendedGroupsWithHttpsOnly", "requirement:properties.enableExtendedGroups:https",
			account(M{"enableExtendedGroups": true, "isHnsEnabled": true, "isNfsV3Enabled": true, "networkAcls": acls(nil)}),
			"supportsHttpsTrafficOnly", acceptance.AzureAccepts(
				acceptance.Remote("properties.supportsHttpsTrafficOnly", true), acceptance.Remote("properties.enableExtendedGroups", true))),
		flags("largeFileSharesOnBlockBlobStorage", []string{"requirement:properties.largeFileSharesState"},
			accountOf("BlockBlobStorage", "Premium_LRS", M{"largeFileSharesState": "Enabled"}), `"BlockBlobStorage"`, acceptance.AzureRejects(`Large file shares are not available for the account`)),
		{
			Name: "infrastructureEncryptionOnStorage", Rules: []string{"requirement:properties.encryption.requireInfrastructureEncryption"},
			Offline: acceptance.OfflineRetired,
			Script: acceptance.FlagsOnCreate(accountOf("Storage", "Standard_LRS", M{"encryption": encryption(nil, M{"requireInfrastructureEncryption": true})}),
				"Standard_LRS Storage", acceptance.AzureRejects(accountInvalid)),
		},
		{
			Name: "queueAccountKeyOnStorage", Rules: []string{"requirement:properties.encryption.services.queue.keyType"},
			Offline: acceptance.OfflineRetired,
			Script: acceptance.FlagsOnCreate(accountOf("Storage", "Standard_LRS", M{"encryption": encryption(M{"queue": M{"keyType": "Account"}}, nil)}),
				`"Storage"`, acceptance.AzureRejects(accountInvalid)),
		},
		{
			Name: "tableAccountKeyOnStorage", Rules: []string{"requirement:properties.encryption.services.table.keyType"},
			Offline: acceptance.OfflineRetired,
			Script: acceptance.FlagsOnCreate(accountOf("Storage", "Standard_LRS", M{"encryption": encryption(M{"table": M{"keyType": "Account"}}, nil)}),
				`"Storage"`, acceptance.AzureRejects(accountInvalid)),
		},
		{
			Name: "customerManagedKeyOnStandardStorage", Rules: []string{"requirement:properties.encryption.keySource"},
			Offline: acceptance.OfflineRetired,
			Script: acceptance.FlagsOnCreate(accountOf("Storage", "Standard_LRS", M{"encryption": encryption(nil, M{"keySource": "Microsoft.Keyvault"})}),
				"Standard_LRS Storage", acceptance.AzureRejects(accountInvalid)),
		},
		{
			// Azure ignores the identity of Microsoft.Storage encryption, so
			// the account asks for a customer-managed key.
			Name: "encryptionIdentityWithoutUserAssigned", Rules: []string{"requirement:properties.encryption.identity.userAssignedIdentity"},
			Template: identityTemplate,
			Script: acceptance.FlagsOnCreate(account(M{"encryption": encryption(nil, M{
				"keySource":          "Microsoft.Keyvault",
				"keyvaultproperties": M{"keyname": "key", "keyvaulturi": "https://kv.vault.azure.net"},
				"identity":           M{"userAssignedIdentity": identity},
			})}), "UserAssigned", acceptance.AzureRejects(`Values for request parameters are invalid: properties\.encryption\.identity\.`)),
		},

		// Transitions of kind.
		{
			Name: "kindUnknownUntilApply", Rules: []string{"transition:kind"},
			Offline: acceptance.OfflineUnknownUntilApply,
			Script: acceptance.ReplacesOnChange(account(M{}), M{"kind": plugins.Unknown, "properties": M{}}, acceptance.AzureRejects(accountInvalid)).
				Saying("may change"),
		},
		{
			Name: "kindToRetired", Rules: []string{"transition:kind"},
			Script: acceptance.RejectsChange(account(M{}), accountOf("Storage", "Standard_LRS", M{}), "retired the Storage kind",
				acceptance.AzureRejects(`Values for request parameters are invalid: kind`)),
		},
		{
			Name: "kindUpgradeToStorageV2", Rules: []string{"transition:kind"},
			Offline: acceptance.OfflineRetired,
			Script:  acceptance.KeepsInPlace(accountOf("Storage", "Standard_LRS", M{}), account(M{})),
		},
		{
			Name: "kindChangeReplaces", Rules: []string{"transition:kind"},
			Script: acceptance.ReplacesOnChange(accountOf("StorageV2", "Premium_LRS", M{}), accountOf("BlockBlobStorage", "Premium_LRS", M{}),
				acceptance.AzureRejects(`Values for request parameters are invalid: kind`)),
		},

		// Transitions of the immutability policy state.
		{
			Name: "immutabilityUnknownUntilApply", Rules: []string{"transition:properties.immutableStorageWithVersioning.immutabilityPolicy.state"},
			Offline: acceptance.OfflineUnknownUntilApply,
			Script: acceptance.KeepsInPlace(account(M{"immutableStorageWithVersioning": immutability("Locked")}),
				account(M{"immutableStorageWithVersioning": immutability(plugins.Unknown)})),
		},
		{
			// Azure sets the policy only on create: an update that adds it
			// fails with PropertyIsImmutable. immutabilityStateUnknown creates
			// an Unlocked one.
			Name: "immutabilityFirstSetLocked", Rules: []string{"transition:properties.immutableStorageWithVersioning.immutabilityPolicy.state"},
			Script: acceptance.FlagsOnCreate(account(M{"immutableStorageWithVersioning": immutability("Locked")}),
				"must be Disabled or Unlocked", acceptance.AzureRejects(`Disabled or Unlocked during account creation`)),
		},
		{
			Name: "immutabilityUnlockReplaces", Rules: []string{"transition:properties.immutableStorageWithVersioning.immutabilityPolicy.state"},
			Offline: acceptance.OfflineIrreversible,
			Script: acceptance.ReplacesOnChange(account(M{"immutableStorageWithVersioning": immutability("Locked")}),
				account(M{"immutableStorageWithVersioning": immutability("Unlocked")}), acceptance.AzureRejects(accountInvalid)),
		},
		{
			Name: "immutabilityLockDisabled", Rules: []string{"transition:properties.immutableStorageWithVersioning.immutabilityPolicy.state"},
			Script: acceptance.RejectsChange(account(M{"immutableStorageWithVersioning": immutability("Disabled")}),
				account(M{"immutableStorageWithVersioning": immutability("Locked")}), "only an Unlocked policy can be locked",
				acceptance.AzureRejects(`immutability policy state can be set to .{0,2}Unlocked, Disabled`)),
		},

		// Transitions of the SAS policy.
		{
			Name: "sasPolicyRemoved", Rules: []string{"transition:properties.sasPolicy"},
			Script: acceptance.WarnsOnChange(
				account(M{"accessTier": "Hot", "sasPolicy": M{"sasExpirationPeriod": "1.00:00:00", "expirationAction": "Log"}}),
				account(M{"accessTier": "Cool"}),
				"Azure keeps the existing SAS policy",
				acceptance.AzureAccepts(acceptance.Remote("properties.sasPolicy.sasExpirationPeriod", "1.00:00:00"))),
		},

		// Retired.
		warns("minimumTLS10", "retired:properties.minimumTlsVersion", account(M{"minimumTlsVersion": "TLS1_0"}), "TLS1_0, which is retired", acceptance.AzureAccepts(acceptance.Remote("properties.minimumTlsVersion", "TLS1_0"))),
		warns("minimumTLS11", "retired:properties.minimumTlsVersion", account(M{"minimumTlsVersion": "TLS1_1"}), "TLS1_1, which is retired", acceptance.AzureAccepts(acceptance.Remote("properties.minimumTlsVersion", "TLS1_1"))),

		// sku_change.
		{
			Name: "skuTierChangeReplaces", Rules: []string{"sku_change"},
			Script: acceptance.ReplacesOnChange(account(M{}), accountOf("StorageV2", "Premium_LRS", M{}),
				acceptance.AzureRejects(`Storage account type Standard_LRS cannot be changed to Premium_LRS`)),
		},
		{
			Name: "skuZonalChangeReplaces", Rules: []string{"sku_change"},
			Script: acceptance.ReplacesOnChange(account(M{}), accountOf("StorageV2", "Standard_ZRS", M{}),
				acceptance.AzureRejects(`Values for request parameters are invalid: sku`)),
		},
		{
			Name: "skuReplicationInPlace", Rules: []string{"sku_change"},
			Script: acceptance.KeepsInPlace(account(M{}), accountOf("StorageV2", "Standard_GRS", M{})),
		},
		{
			// The SKU may change tier, so an unknown one plans a replacement.
			Name: "skuUnknownUntilApply", Rules: []string{"sku_change"},
			Offline: acceptance.OfflineUnknownUntilApply,
			Script: acceptance.ReplacesOnChange(account(M{}), M{"sku": M{"name": plugins.Unknown}, "properties": M{}},
				acceptance.AzureRejects(accountInvalid)).Saying("may change tier or replication"),
		},

		// Requests.
		{
			// An account created without the property stores none, and an
			// update that sends it, even as false, is rejected as read-only;
			// an update that omits it keeps Azure's value.
			Name: "encryptionUpdateOmitsInfrastructureEncryption", Rules: []string{"omit_on_update:properties.encryption.requireInfrastructureEncryption"},
			Script: acceptance.Omits(
				account(M{"accessTier": "Hot", "encryption": encryption(nil, nil)}),
				account(M{"accessTier": "Cool", "encryption": encryption(nil, M{"requireInfrastructureEncryption": false})}),
				readOnly("requireInfrastructureEncryption"),
				acceptance.RemoteAbsent("properties.encryption.requireInfrastructureEncryption"),
				acceptance.Remote("properties.accessTier", "Cool"),
			),
		},
		{
			// An explicit null is omitted too: the configuration does not
			// manage the property, and Azure keeps its value.
			Name: "encryptionUpdateOmitsNullInfrastructureEncryption", Rules: []string{"omit_on_update:properties.encryption.requireInfrastructureEncryption"},
			Script: acceptance.Omits(
				account(M{"accessTier": "Hot", "encryption": encryption(nil, nil)}),
				account(M{"accessTier": "Cool", "encryption": encryption(nil, M{"requireInfrastructureEncryption": nil})}),
				acceptance.AzureAccepts(acceptance.RemoteAbsent("properties.encryption.requireInfrastructureEncryption"), acceptance.Remote("properties.accessTier", "Cool")),
				acceptance.RemoteAbsent("properties.encryption.requireInfrastructureEncryption"),
				acceptance.Remote("properties.accessTier", "Cool"),
			),
		},
		{
			// Azure rejects an explicit null on an account created with the
			// property as read-only; the plugin omits it and Azure keeps the
			// value. azapi_resource refreshes that value into the state, so
			// the next plan shows a diff unless the configuration sets
			// ignore_null_property.
			Name: "encryptionUpdateOmitsNullKeptInfrastructureEncryption", Rules: []string{"omit_on_update:properties.encryption.requireInfrastructureEncryption"},
			Script: acceptance.Omits(
				account(M{"accessTier": "Hot", "encryption": encryption(nil, M{"requireInfrastructureEncryption": true})}),
				account(M{"accessTier": "Cool", "encryption": encryption(nil, M{"requireInfrastructureEncryption": nil})}),
				readOnly("requireInfrastructureEncryption"),
				acceptance.Remote("properties.encryption.requireInfrastructureEncryption", true),
				acceptance.Remote("properties.accessTier", "Cool"),
			).NullShowsDiff(),
		},
		{
			// An account created with the property keeps it when an update
			// omits it; Azure accepts it unchanged too, so the omission only
			// has to be harmless here.
			Name: "encryptionUpdateOmitsUnchangedInfrastructureEncryption", Rules: []string{"omit_on_update:properties.encryption.requireInfrastructureEncryption"},
			Script: acceptance.Omits(
				account(M{"accessTier": "Hot", "encryption": encryption(nil, M{"requireInfrastructureEncryption": true})}),
				account(M{"accessTier": "Cool", "encryption": encryption(nil, M{"requireInfrastructureEncryption": true})}),
				acceptance.AzureAccepts(acceptance.Remote("properties.encryption.requireInfrastructureEncryption", true), acceptance.Remote("properties.accessTier", "Cool")),
				acceptance.Remote("properties.encryption.requireInfrastructureEncryption", true),
				acceptance.Remote("properties.accessTier", "Cool"),
			),
		},

		// Drift.
		{
			Name: "bypassWrittenDifferently", Rules: []string{"equivalent:properties.networkAcls.bypass"},
			Script: acceptance.NoDrift(account(M{"networkAcls": M{"defaultAction": "Allow", "bypass": "metrics,AzureServices"}}),
				acceptance.Changes{"equivalent:properties.networkAcls.bypass": account(M{"networkAcls": M{"defaultAction": "Allow", "bypass": "Logging, AzureServices"}})},
				acceptance.Remote("properties.networkAcls.bypass", "Metrics, AzureServices")),
		},
		{
			Name: "extendedLocationWrittenDifferently", Rules: []string{"equivalent:extendedLocation.name"},
			Offline: acceptance.OfflineRegistration,
			Script: acceptance.NoDrift(edge("Los Angeles"), acceptance.Changes{"equivalent:extendedLocation.name": edge("Dallas")},
				acceptance.Remote("extendedLocation.name", "losangeles")),
		},
	}
	// Each AD property is required on its own: a complete set but for one is
	// rejected for that property.
	for _, omit := range []struct{ name, property string }{
		{"activeDirectoryWithoutDomainName", "domainName"},
		{"activeDirectoryWithoutDomainGUID", "domainGuid"},
		{"activeDirectoryWithoutAzureStorageSid", "azureStorageSid"},
		{"activeDirectoryWithoutDomainSid", "domainSid"},
		{"activeDirectoryWithoutForestName", "forestName"},
		{"activeDirectoryWithoutNetBiosDomainName", "netBiosDomainName"},
	} {
		properties := M{
			"domainName": "contoso.com", "domainGuid": "aebfc118-9fa9-4732-a21f-d98e41a77ae1", "netBiosDomainName": "contoso",
			"forestName": "contoso.com", "domainSid": "S-1-5-21-1-2-3", "azureStorageSid": "S-1-5-21-1-2-3-4",
		}
		delete(properties, omit.property)
		cases = append(cases, flags(omit.name,
			[]string{"requirement:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties." + omit.property},
			ad(M{"directoryServiceOptions": "AD", "activeDirectoryProperties": properties}), "directoryServiceOptions` is AD",
			acceptance.AzureRejects(`The required property `+omit.property+` is missing\.`)))
	}
	return acceptance.Suite{
		Type: "Microsoft.Storage/storageAccounts",
		Fixture: acceptance.Fixture{
			Location: true,
			Envelope: func(acceptance.Data) M { return M{"kind": "StorageV2", "sku": M{"name": "Standard_LRS"}} },
			// Azure refuses an account operation while another, such as a
			// replication change, is still running, and a name until the
			// account replaced is gone.
			Extra: `retry = {
    error_message_regex = ["PendingTransactionAlreadyExists", "StorageAccountOperationInProgress", "StorageAccountAlreadyTaken"]
  }`,
		},
		Gating: account(M{"networkAcls": acls(M{"ipRules": []any{M{"value": "10.0.0.1"}}})}),
		Cases:  cases,
	}
}

func TestAccStorageAccounts(t *testing.T) {
	acceptance.Run(t, storageAccountsSuite())
}
