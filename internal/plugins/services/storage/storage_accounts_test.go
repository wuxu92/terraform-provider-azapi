package storage_test

import (
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/acceptance"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/storage"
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

// retiredKind explains why cases on Storage and BlobStorage accounts are
// offline.
const retiredKind = "Azure no longer creates Storage or BlobStorage accounts, the only kinds the rule rejects"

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

// warns is a case for a KnownValues check: Azure rejects a value its API
// definition does not list.
func warns(name, rule string, body M, value string, ev acceptance.Evidence) acceptance.Case {
	return acceptance.Case{
		Name: name, Rules: []string{"validate:" + rule},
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
				"tenantId": "72031ed9-9b48-4bb7-804a-0d1a2a44e7be", "resourceId": "not-an-id",
			}}})}), "resource ID", acceptance.AzureRejects(`Values for request parameters are invalid: networkAcls\.resourceAccessRules\[\*\]\.resourceId`)),
		flags("resourceAccessRuleTenantNotUUID", []string{"validate:properties.networkAcls.resourceAccessRules[].tenantId"},
			account(M{"networkAcls": acls(M{"resourceAccessRules": []any{M{"tenantId": "contoso", "resourceId": acceptance.Expr(
				`"/subscriptions/${data.azapi_client_config.current.subscription_id}/resourceGroups/${azapi_resource.resourceGroup.name}/providers/Microsoft.Synapse/workspaces/ws"`,
				"/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Synapse/workspaces/ws")}}})}),
			"UUID", acceptance.AzureAccepts(acceptance.Remote("properties.networkAcls.resourceAccessRules[0].tenantId", "contoso"))),
		{
			Name: "encryptionIdentityNotUserAssigned",
			Rules: []string{
				"validate:properties.encryption.identity.userAssignedIdentity",
				"requirement:properties.encryption.identity.userAssignedIdentity",
			},
			Script: acceptance.FlagsOnCreate(account(M{"encryption": encryption(nil, M{"identity": M{"userAssignedIdentity": subnetID}})}),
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
		flags("domainGUIDNotUUID", []string{"validate:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainGuid"},
			ad(M{"directoryServiceOptions": "None", "activeDirectoryProperties": M{
				"domainName": "contoso.com", "domainGuid": "contoso", "netBiosDomainName": "contoso", "forestName": "contoso.com",
				"domainSid": "S-1-5-21-1-2-3", "azureStorageSid": "S-1-5-21-1-2-3-4",
			}}), "UUID", acceptance.AzureAccepts(acceptance.Remote("properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainGuid", "contoso"))),
		warns("kindUnknown", "kind", accountOf("StorageV3", "Standard_LRS", M{}), "StorageV3", acceptance.AzureRejects(`Account property kind is invalid for the request`)),
		warns("skuUnknown", "sku.name", accountOf("StorageV2", "Standard_XRS", M{}), "Standard_XRS", acceptance.AzureRejects(`AccountType Standard_XRS is invalid`)),
		warns("allowedCopyScopeUnknown", "properties.allowedCopyScope", account(M{"allowedCopyScope": "Anywhere"}), "Anywhere", acceptance.AzureRejects(`The value 'Anywhere' is not allowed for property AllowedCopyScope`)),
		warns("dnsEndpointTypeUnknown", "properties.dnsEndpointType", account(M{"dnsEndpointType": "Custom"}), "Custom", acceptance.AzureRejects(`The value 'Custom' is not allowed for property DnsEndpointType`)),
		warns("minimumTLSVersionUnknown", "properties.minimumTlsVersion", account(M{"minimumTlsVersion": "TLS1_9"}), "TLS1_9", acceptance.AzureRejects(`The value 'TLS1_9' is not allowed for property MinimumTlsVersion`)),
		warns("bypassUnknown", "properties.networkAcls.bypass",
			account(M{"networkAcls": acls(M{"bypass": "AzureServices, Everything"})}), "AzureServices, Everything", acceptance.AzureRejects(`RequestIsNotValidJson`)),
		warns("publicNetworkAccessUnknown", "properties.publicNetworkAccess", account(M{"publicNetworkAccess": "Sometimes"}), "Sometimes", acceptance.AzureRejects(`The value 'Sometimes' is not allowed for property PublicNetworkAccess`)),
		warns("routingChoiceUnknown", "properties.routingPreference.routingChoice",
			account(M{"routingPreference": M{"routingChoice": "Scenic"}}), "Scenic", acceptance.AzureRejects(`The value 'Scenic' is not allowed for property RoutingChoices`)),
		warns("sasExpirationActionUnknown", "properties.sasPolicy.expirationAction",
			account(M{"sasPolicy": M{"sasExpirationPeriod": "1.00:00:00", "expirationAction": "Explode"}}), "Explode", acceptance.AzureRejects(`Values for request parameters are invalid: sasPolicy\.expirationAction`)),
		warns("queueKeyTypeUnknown", "properties.encryption.services.queue.keyType",
			account(M{"encryption": encryption(M{"queue": M{"keyType": "Tenant"}}, nil)}), "Tenant", acceptance.AzureRejects(`RequestIsNotValidJson`)),
		warns("tableKeyTypeUnknown", "properties.encryption.services.table.keyType",
			account(M{"encryption": encryption(M{"table": M{"keyType": "Tenant"}}, nil)}), "Tenant", acceptance.AzureRejects(`RequestIsNotValidJson`)),
		{
			// On create the first-set transition rejects every state but
			// Disabled and Unlocked.
			Name: "immutabilityStateUnknown", Rules: []string{"validate:properties.immutableStorageWithVersioning.immutabilityPolicy.state"},
			Script: acceptance.WarnsOnChange(account(M{"immutableStorageWithVersioning": immutability("Unlocked")}),
				account(M{"immutableStorageWithVersioning": immutability("Frozen")}), "Frozen",
				acceptance.AzureRejects(`The value 'Frozen' is not allowed for property ImmutabilityPolicyState`)),
		},
		warns("defaultSharePermissionUnknown", "properties.azureFilesIdentityBasedAuthentication.defaultSharePermission",
			ad(M{"directoryServiceOptions": "None", "defaultSharePermission": "Everything"}), "Everything", acceptance.AzureRejects(`The value 'Everything' is not allowed for property DefaultSharePermission`)),
		warns("directoryServiceOptionsUnknown", "properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions",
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
			Name: "requireInfrastructureEncryptionReplaces", Rules: []string{"force_new:properties.encryption.requireInfrastructureEncryption"},
			Script: acceptance.ReplacesOnChange(account(M{"encryption": encryption(nil, nil)}),
				account(M{"encryption": encryption(nil, M{"requireInfrastructureEncryption": true})}),
				readOnly("requireInfrastructureEncryption")),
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
			Offline: "an Azure Extended Zone needs a subscription registered for it",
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
		flags("extendedGroupsWithHttpsOnly", []string{"requirement:properties.enableExtendedGroups:https"},
			account(M{"enableExtendedGroups": true, "isHnsEnabled": true, "isNfsV3Enabled": true, "networkAcls": acls(nil)}),
			"supportsHttpsTrafficOnly", acceptance.AzureAccepts(
				acceptance.Remote("properties.supportsHttpsTrafficOnly", true), acceptance.Remote("properties.enableExtendedGroups", true))),
		flags("largeFileSharesOnBlockBlobStorage", []string{"requirement:properties.largeFileSharesState"},
			accountOf("BlockBlobStorage", "Premium_LRS", M{"largeFileSharesState": "Enabled"}), `"BlockBlobStorage"`, acceptance.AzureRejects(`Large file shares are not available for the account`)),
		{
			Name: "infrastructureEncryptionOnStorage", Rules: []string{"requirement:properties.encryption.requireInfrastructureEncryption"},
			Offline: retiredKind,
			Script: acceptance.FlagsOnCreate(accountOf("Storage", "Standard_LRS", M{"encryption": encryption(nil, M{"requireInfrastructureEncryption": true})}),
				"Standard_LRS Storage", acceptance.AzureRejects(accountInvalid)),
		},
		{
			Name: "queueAccountKeyOnStorage", Rules: []string{"requirement:properties.encryption.services.queue.keyType"},
			Offline: retiredKind,
			Script: acceptance.FlagsOnCreate(accountOf("Storage", "Standard_LRS", M{"encryption": encryption(M{"queue": M{"keyType": "Account"}}, nil)}),
				`"Storage"`, acceptance.AzureRejects(accountInvalid)),
		},
		{
			Name: "tableAccountKeyOnStorage", Rules: []string{"requirement:properties.encryption.services.table.keyType"},
			Offline: retiredKind,
			Script: acceptance.FlagsOnCreate(accountOf("Storage", "Standard_LRS", M{"encryption": encryption(M{"table": M{"keyType": "Account"}}, nil)}),
				`"Storage"`, acceptance.AzureRejects(accountInvalid)),
		},
		{
			Name: "customerManagedKeyOnStandardStorage", Rules: []string{"requirement:properties.encryption.keySource"},
			Offline: retiredKind,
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
		flags("activeDirectoryWithoutProperties", []string{
			"requirement:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainName",
			"requirement:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainGuid",
			"requirement:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.azureStorageSid",
			"requirement:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainSid",
			"requirement:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.forestName",
			"requirement:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.netBiosDomainName",
		}, ad(M{"directoryServiceOptions": "AD"}), "directoryServiceOptions` is AD", acceptance.AzureRejects(`Account property azureFilesIdentityBasedAuthentication\.activeDirectoryProperties is required`)),

		// Transitions of kind.
		{
			Name: "kindFirstSet", Rules: []string{"transition:kind"},
			Offline: "kind is required, so an account always has one",
			Script:  acceptance.KeepsInPlace(M{"kind": nil, "properties": M{}}, account(M{})),
		},
		{
			Name: "kindUnknownUntilApply", Rules: []string{"transition:kind"},
			Offline: "a value unknown until apply needs a resource replaced on every plan, which never converges",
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
			Offline: retiredKind,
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
			Offline: "a value unknown until apply needs a resource replaced on every plan, which never converges",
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
			Offline: "only locking an Unlocked policy produces a Locked one, and a Locked policy blocks deleting the account",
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
		flags("minimumTLS10", []string{"retired:properties.minimumTlsVersion"}, account(M{"minimumTlsVersion": "TLS1_0"}), "TLS1_0, which is retired", acceptance.AzureAccepts(acceptance.Remote("properties.minimumTlsVersion", "TLS1_0"))),
		flags("minimumTLS11", []string{"retired:properties.minimumTlsVersion"}, account(M{"minimumTlsVersion": "TLS1_1"}), "TLS1_1, which is retired", acceptance.AzureAccepts(acceptance.Remote("properties.minimumTlsVersion", "TLS1_1"))),
		{
			Name: "minimumTLSAlreadyRetired", Rules: []string{"retired:properties.minimumTlsVersion"},
			Offline: "creating an account with TLS1_0 fails the same rule, so no step makes an account that already has it",
			Script: acceptance.WarnsOnChange(account(M{"minimumTlsVersion": "TLS1_0"}),
				account(M{"minimumTlsVersion": "TLS1_0", "allowBlobPublicAccess": false}), "TLS1_0, which is retired", acceptance.AzureAccepts()),
		},

		// sku_change.
		{
			Name: "skuTierChangeReplaces", Rules: []string{"sku_change"},
			Script: acceptance.ReplacesOnChange(account(M{}), accountOf("StorageV2", "Premium_LRS", M{}),
				acceptance.AzureRejects(`Storage account type Standard_LRS cannot be changed to Premium_LRS`)),
		},
		{
			Name: "skuZonalChangeReplaces", Rules: []string{"sku_change"},
			Script: acceptance.ReplacesOnChange(account(M{}), accountOf("StorageV2", "Standard_GZRS", M{}),
				acceptance.AzureRejects(`Sku update not available|Values for request parameters are invalid: sku`)),
		},
		{
			Name: "skuMigrationPairInPlace", Rules: []string{"sku_change"}, Expensive: true,
			Script: acceptance.KeepsInPlace(account(M{}), accountOf("StorageV2", "Standard_ZRS", M{})),
		},
		{
			Name: "skuReplicationInPlace", Rules: []string{"sku_change"},
			Script: acceptance.KeepsInPlace(account(M{}), accountOf("StorageV2", "Standard_GRS", M{})),
		},

		// Requests.
		{
			// Azure keeps the value of an update that omits it, so the resend
			// is only a safeguard.
			Name: "encryptionUpdateResendsInfrastructureEncryption", Rules: []string{"resend_immutable:properties.encryption.requireInfrastructureEncryption"},
			Script: acceptance.Resends(
				account(M{"accessTier": "Hot", "encryption": encryption(nil, M{"requireInfrastructureEncryption": true})}),
				account(M{"accessTier": "Cool", "encryption": encryption(nil, nil)}),
				acceptance.AzureAccepts(acceptance.Remote("properties.encryption.requireInfrastructureEncryption", true)),
				acceptance.Remote("properties.encryption.requireInfrastructureEncryption", true),
				acceptance.Remote("properties.accessTier", "Cool"),
			),
		},

		// Drift.
		{
			Name: "bypassWrittenDifferently", Rules: []string{"equivalent:properties.networkAcls.bypass"},
			Script: acceptance.NoDrift(account(M{"networkAcls": M{"defaultAction": "Allow", "bypass": "metrics,AzureServices"}}),
				acceptance.Remote("properties.networkAcls.bypass", "Metrics, AzureServices")),
		},
		{
			Name: "extendedLocationWrittenDifferently", Rules: []string{"equivalent:extendedLocation.name"},
			Offline: "an Azure Extended Zone needs a subscription registered for it",
			Script: acceptance.NoDrift(edge("Los Angeles"),
				acceptance.Remote("extendedLocation.name", "losangeles")),
		},
	}
	return acceptance.Suite{
		Plugin: storage.StorageAccounts(),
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
		Gating: account(M{"minimumTlsVersion": "TLS1_0"}),
		Cases:  cases,
	}
}

func TestAccStorageAccounts(t *testing.T) {
	acceptance.Run(t, storageAccountsSuite())
}
