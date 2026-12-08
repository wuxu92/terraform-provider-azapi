---
layout: "azapi"
page_title: "Feature: Resource Plugins"
description: |-
  This guide covers resource plugins in the AzAPI provider: curated, per-resource-type rules that make `azapi_resource` catch invalid configuration at plan time and send the requests some APIs require.

---

Resource plugins attach curated knowledge about specific Azure resource types to `azapi_resource`. With plugins enabled, `azapi_resource` keeps its schema and its `body` attribute unchanged, and additionally:

- validates `name` and `body` values the embedded API definitions do not constrain, such as name formats, number ranges, UUIDs, resource IDs, and enum values: most Azure enums accept values added later, so the definitions accept any string for them; a plugin limits such a property to the values its API version defines, ignoring case,
- rejects at plan time changes and property combinations the API refuses, and resource types `azapi_resource` cannot manage,
- plans replacement when the API cannot change a value in place,
- warns about settings that have no effect, retired values and changes Azure does not apply,
- adjusts the request body where the API requires it,
- ignores differences in how Azure writes a value back, such as letter case or an IP address returned as a `/32` block, so they don't show up as changes.

Rules are keyed by resource type and API version range, so they apply to every API version you choose within that range.

## Enable resource plugins

Resource plugins are off by default. Enable them in the provider block, or set the `ARM_ENABLE_RESOURCE_PLUGINS` environment variable to `true`:

```hcl
provider "azapi" {
  enable_resource_plugins = true
}
```

Setting `schema_validation_enabled = false` on a resource also turns off its plugin validation: the rules listed under Validation below. Plan-time checks, replacement, request adjustments and drift rules still apply. Terraform checks the embedded schema before it configures the provider, so a configuration with schema errors reports those first, and plugin findings appear once they are fixed. `terraform validate` never runs plugins.

Plugin findings are reported as errors when a plugin is enforced for the resource type. An advisory plugin reports the same findings as warnings. Some findings are warnings in either mode. Replacement is planned in both modes when a plugin finds a change the API cannot apply in place: `terraform plan` shows the resource as replaced, and `terraform apply` deletes it and creates it again. Because `body` is a single attribute, Terraform shows `body` as the attribute that forces replacement; the provider adds a warning naming the property that caused it. To keep a resource from being deleted, set `lifecycle { prevent_destroy = true }`.

Plan-time checks and replacement decisions also see values from the last read of the resource for the properties a plugin needs, such as a Key Vault retention period set outside Terraform. So adding a property to the configuration with the value the resource already has, or the value Azure uses when it is omitted, does not plan a replacement. With `terraform plan -refresh=false`, those values can be stale. A value that differs from the current one only in letter case, or that is equivalent to it as described under Drift, does not count as a change.

## Covered resource types

### Microsoft.Authorization/roleAssignments (API versions 2020-04-01-preview and later, advisory)

Validation:

- `name`: a UUID.
- `properties.principalId`: a UUID.
- `properties.roleDefinitionId`: the resource ID of a role definition.
- `properties.principalType`: a value the API version defines (`User`, `Group`, `ServicePrincipal`, `ForeignGroup`; `Device` from 2020-10-01-preview; `AgentUser` and `AgentServicePrincipal` from 2022-04-01).
- `properties.description` and `properties.condition`: not empty.
- `properties.conditionVersion`: `2.0`.

Plan-time checks:

- `properties.conditionVersion` requires `properties.condition`.
- Warning, whenever `properties.delegatedManagedIdentityResourceId` is set: if it names an identity in another tenant, Azure returns 404 when reading the role assignment unless the request names that tenant, and Terraform drops the role assignment from state. Set `read_query_parameters = { tenantId = ["<identity tenant ID>"] }` in that case. The plugin cannot tell which tenant the identity is in, so the warning also appears for an identity in the same tenant.

Replacement:

- Changes to `properties.principalId`, other than in letter case.

Request adjustments:

- An update sends `null` for `properties.description`, `properties.condition` and `properties.conditionVersion` when the configuration omits them and the role assignment has them, so removing them from the configuration clears them in Azure.

Drift:

- `properties.principalId` is compared case-insensitively.

### Microsoft.KeyVault/vaults (API versions 2019-09-01 and later, enforced)

Validation:

- `name`: 3-24 characters; starts with a letter, ends with a letter or digit, and contains only letters, digits and non-consecutive hyphens.
- `properties.softDeleteRetentionInDays`: a whole number from 7 to 90.
- `properties.enablePurgeProtection`: only `true` is accepted. Omit the property to leave purge protection disabled.
- `properties.sku.family`, `properties.networkAcls.defaultAction` and `properties.networkAcls.bypass`: a value the API version defines.
- `properties.networkAcls.ipRules[*].value`: a public IPv4 address or public IPv4 CIDR block. Private ranges (10.x, 172.16-31.x, 192.168.x) are rejected, as Azure does.
- `properties.networkAcls.virtualNetworkRules[*].id`: a subnet resource ID.
- `properties.accessPolicies`: at most 1024 entries. `properties.accessPolicies[*].objectId`: a UUID.
- `properties.accessPolicies[*].permissions.keys`, `.secrets`, `.certificates` and `.storage`: Key Vault permissions the API version defines, compared case-insensitively. `all` and the key permissions `release`, `rotate`, `getrotationpolicy` and `setrotationpolicy` are accepted in every version, although some versions do not define them.

Plan-time checks:

- Changing `properties.softDeleteRetentionInDays` after it has been set is rejected; the retention period of a vault is fixed. This also applies when the retention was set outside the configuration.
- Warning: `properties.accessPolicies` are ignored by Azure when `properties.enableRbacAuthorization` is `true`.

Request adjustments:

- The Key Vault API rejects a request without `properties.accessPolicies`, even for vaults that use RBAC authorization. When `body` omits it, the provider sends an empty list on create and the vault's current access policies on update, so policies managed outside the resource are kept. Set `accessPolicies = []` to remove all access policies.
- `properties.createMode` is sent only on create. With `createMode = "recover"`, Azure accepts an update request but applies none of it, `tags` included, so updates omit it.

Drift:

- `properties.sku.name`, `properties.networkAcls.defaultAction`, `properties.networkAcls.bypass` and subnet IDs in `properties.networkAcls.virtualNetworkRules` are compared case-insensitively.
- Access policy permission lists (`keys`, `secrets`, `certificates`, `storage`) are compared as sets, ignoring order and case.
- An IP rule `203.0.113.4` matches `203.0.113.4/32`, and IP rules and virtual network rules match by value and ID regardless of order, unless `list_unique_id_property` says otherwise.

Soft delete:

The plugin does not purge or recover vaults. Destroying a vault leaves it soft-deleted for `properties.softDeleteRetentionInDays`, and its name cannot be reused until it is purged. To purge it on destroy, add an `azapi_resource_action` that runs the `purge` action when it is destroyed, and make the vault depend on it, so Terraform destroys the vault first:

```hcl
resource "azapi_resource_action" "purge_vault" {
  type             = "Microsoft.KeyVault/locations/deletedVaults@2023-07-01"
  resource_id      = "/subscriptions/${local.subscription_id}/providers/Microsoft.KeyVault/locations/${local.location}/deletedVaults/${local.vault_name}"
  action           = "purge"
  method           = "POST"
  when             = "destroy"
  ignore_not_found = true
}

resource "azapi_resource" "vault" {
  type      = "Microsoft.KeyVault/vaults@2023-07-01"
  parent_id = local.resource_group_id
  name      = local.vault_name
  location  = local.location
  # body = ...

  depends_on = [azapi_resource_action.purge_vault]
}
```

Build `resource_id` from the same values the vault uses, not from `azapi_resource.vault` attributes, which would create a dependency cycle. The purge runs only when the action resource is destroyed, not when the vault alone is replaced. Azure rejects the purge of a vault with purge protection enabled, so don't use this for those vaults.

### Microsoft.KeyVault/vaults/accessPolicies (API versions 2016-10-01 and later, enforced)

Plan-time checks:

- The plan fails for every `azapi_resource` of this type. The API has only a PUT for access policies, no GET or DELETE, so `azapi_resource` would retry reading them after the PUT until the create timeout. Set the access policies in `properties.accessPolicies` of the `Microsoft.KeyVault/vaults` resource instead. The list replaces the vault's access policies, so include every policy the vault should have:

```hcl
resource "azapi_resource" "vault" {
  type      = "Microsoft.KeyVault/vaults@2023-07-01"
  parent_id = azapi_resource.resource_group.id
  name      = "kv-example-01"
  location  = "westus2"
  body = {
    properties = {
      tenantId = data.azapi_client_config.current.tenant_id
      sku      = { family = "A", name = "standard" }
      accessPolicies = [{
        tenantId    = data.azapi_client_config.current.tenant_id
        objectId    = data.azapi_client_config.current.object_id
        permissions = { secrets = ["Get", "List"] }
      }]
    }
  }
}
```

### Microsoft.Network/expressRouteCircuits (API versions 2018-08-01 and later, advisory)

Validation:

- `sku.tier` and `sku.family`: a value the API version defines.
- `properties.expressRoutePort.id`: an ExpressRoute port resource ID.

Plan-time checks:

- `properties.serviceProviderProperties` cannot be set together with `properties.expressRoutePort` or `properties.bandwidthInGbps`.
- `properties.serviceProviderProperties` requires `serviceProviderName`, `peeringLocation` and `bandwidthInMbps`; `properties.expressRoutePort` requires `properties.bandwidthInGbps`.
- `sku.family` cannot be `MeteredData` when `sku.tier` is `Basic` or `Local`, on create. When the configuration omits them, `sku.tier` is taken to be `Standard` and `sku.family` `UnlimitedData`, as Azure assumes.
- From API version 2025-09-01: a `MultiCloud` circuit requires `properties.partnerAccountId` or `properties.activationKey`, on create.
- Changing `serviceProviderName`, `peeringLocation` or `properties.expressRoutePort.id`, decreasing `bandwidthInMbps`, or changing `sku.family` from `UnlimitedData` to `MeteredData`, plans a replacement.
- Warning, from API version 2021-08-01: `properties.authorizationKey` is not applied when the circuit is created. Apply again after creation to set it.

Request adjustments:

- An update resends the circuit's current `properties.peerings` and `properties.authorizations` when `body` omits them, so peerings and authorizations managed as separate resources are kept.

Drift:

- `serviceProviderName` and `peeringLocation` are compared case-insensitively.

### Microsoft.Storage/storageAccounts (API versions 2023-05-01 and later, advisory)

Validation:

- `properties.networkAcls.ipRules[*].value`: a public IPv4 address, or a public IPv4 CIDR block with a prefix of /30 or shorter.
- `properties.networkAcls.virtualNetworkRules[*].id`: a subnet resource ID. `properties.networkAcls.resourceAccessRules[*].resourceId`: a resource ID; `.tenantId`: a UUID.
- `properties.encryption.identity.userAssignedIdentity`: a user-assigned identity resource ID. `properties.encryption.keyvaultproperties.keyvaulturi`: an `https` URL.
- `properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainGuid`: a UUID.
- `kind`, `sku.name`, `properties.allowedCopyScope`, `properties.dnsEndpointType`, `properties.minimumTlsVersion`, `properties.publicNetworkAccess`, `properties.routingPreference.routingChoice`, `properties.sasPolicy.expirationAction`, the queue and table `keyType`, `properties.immutableStorageWithVersioning.immutabilityPolicy.state`, and `properties.azureFilesIdentityBasedAuthentication.defaultSharePermission` and `.directoryServiceOptions`: a value the API version defines, so `StandardV2_LRS` is a valid `sku.name` only in the API versions that define it. `properties.networkAcls.bypass`: a comma-separated list of the values the API version defines.

Plan-time checks:

- `properties.accessTier` requires `kind` `BlobStorage`, `FileStorage` or `StorageV2`.
- `properties.isHnsEnabled = true` requires `kind` `BlobStorage`, `BlockBlobStorage` or `StorageV2`.
- `properties.isNfsV3Enabled = true` requires `isHnsEnabled = true`, and a `Standard` `StorageV2` or `Premium` `BlockBlobStorage` account.
- `properties.enableExtendedGroups = true` requires `isNfsV3Enabled = true` and `supportsHttpsTrafficOnly = false`.
- `properties.largeFileSharesState = Enabled` requires `kind` `FileStorage` or `StorageV2`.
- `properties.encryption.requireInfrastructureEncryption = true` requires a `StorageV2` account, or a `Premium` `BlockBlobStorage` or `FileStorage` account.
- `properties.encryption.services.queue.keyType` and `.table.keyType` cannot be `Account` when `kind` is `Storage`.
- `properties.encryption.keySource = Microsoft.Keyvault` requires a `StorageV2` account or a `Premium` account.
- `properties.encryption.identity.userAssignedIdentity` requires an `identity.type` that includes `UserAssigned`.
- `properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions = AD` requires `activeDirectoryProperties` `domainName`, `domainGuid`, `azureStorageSid`, `domainSid`, `forestName` and `netBiosDomainName`.
- `properties.immutableStorageWithVersioning.immutabilityPolicy.state` must start as `Disabled` or `Unlocked`, and only `Unlocked` can change to `Locked`.
- Changing `kind` to the retired `Storage` or `BlobStorage` kinds is rejected.
- `properties.minimumTlsVersion` `TLS1_0` and `TLS1_1` are rejected for new configurations, with a warning when an existing account keeps them.
- Warning: removing `properties.sasPolicy` from the configuration does not remove the SAS policy from the account.

Replacement:

- Changes to `extendedLocation.name`, `properties.isHnsEnabled`, `properties.isNfsV3Enabled`, `properties.dnsEndpointType`, `properties.encryption.requireInfrastructureEncryption`, and the queue and table `keyType`. Adding one of these properties to the configuration replaces the account only when the value differs from the account's. When Azure does not report the property, the account's value is taken to be `Standard` for `dnsEndpointType`, `Service` for the `keyType`s, and `false` for `isHnsEnabled`, `isNfsV3Enabled` and `requireInfrastructureEncryption`.
- A `kind` change other than `Storage` or `BlobStorage` to `StorageV2`.
- A `sku.name` tier change (`Standard` / `Premium`), or a replication change across the zonal boundary other than to its migration pair (`LRS`/`ZRS`, `GRS`/`GZRS`, `RAGRS`/`RAGZRS`).
- Any change of a `Locked` immutability policy state.

Request adjustments:

- The API rejects a request without `properties.accessTier` when `kind` is `BlobStorage`, `FileStorage` or `StorageV2`. When `body` omits it, the provider sends `Hot` on create and the account's current tier on update, so a tier changed outside the resource is kept.
- An update that sends `properties.encryption` without `requireInfrastructureEncryption` resends the account's current value, which the API requires.

Drift:

- `properties.networkAcls.bypass` is compared as a comma-separated set, ignoring order and case.
- `extendedLocation.name` is compared as a location name, ignoring case and spaces.

## Example

```hcl
provider "azapi" {
  enable_resource_plugins = true
}

data "azapi_client_config" "current" {}

resource "azapi_resource" "resourceGroup" {
  type     = "Microsoft.Resources/resourceGroups@2024-03-01"
  name     = "example-rg"
  location = "westus"
}

resource "azapi_resource" "vault" {
  type      = "Microsoft.KeyVault/vaults@2025-05-01"
  parent_id = azapi_resource.resourceGroup.id
  name      = "kv--example"
  location  = "westus"
  body = {
    properties = {
      tenantId                  = data.azapi_client_config.current.tenant_id
      sku                       = { family = "A", name = "standard" }
      enableRbacAuthorization   = true
      softDeleteRetentionInDays = 100
    }
  }
}
```

`terraform plan` reports both problems before any request reaches Azure:

```
Error: Invalid configuration

  with azapi_resource.vault,
  on main.tf line 16, in resource "azapi_resource" "vault":
  16:   name      = "kv--example"

`name` must start with a letter, end with a letter or digit, and contain only
letters, digits and non-consecutive hyphens, got "kv--example".

Reported by the azapi resource plugin for Microsoft.KeyVault/vaults.

Error: Invalid configuration

  with azapi_resource.vault,
  on main.tf line 18, in resource "azapi_resource" "vault":
  18:   body = {
  19:     properties = {
  20:       tenantId                  = data.azapi_client_config.current.tenant_id
  21:       sku                       = { family = "A", name = "standard" }
  22:       enableRbacAuthorization   = true
  23:       softDeleteRetentionInDays = 100
  24:     }
  25:   }

`properties.softDeleteRetentionInDays` must be between 7 and 90, got 100.

Reported by the azapi resource plugin for Microsoft.KeyVault/vaults.
```
