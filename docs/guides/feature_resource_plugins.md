---
layout: "azapi"
page_title: "Feature: Resource Plugins"
description: |-
  This guide covers resource plugins in the AzAPI provider: curated, per-resource-type rules that make `azapi_resource` catch invalid configuration at plan time and send the requests some APIs require.

---

Resource plugins attach curated knowledge about specific Azure resource types to `azapi_resource`. With plugins enabled, `azapi_resource` keeps its schema and its `body` attribute unchanged, and additionally:

- validates `name` and `body` values the embedded API definitions do not constrain, such as name formats, number ranges, UUIDs and resource IDs,
- warns about enum values the API version does not define: most Azure enums accept values added later, so such a value is a warning, never an error,
- rejects at plan time changes and property combinations the API refuses, and resource types `azapi_resource` cannot manage,
- warns about settings that have no effect, retired values and changes Azure does not apply,

and, only for resources that opt in and resource types the provider configuration allows:

- plans replacement when the API cannot change a value in place,
- adjusts the request body where the API requires it,
- ignores differences in how Azure writes a value back, such as letter case or an IP address returned as a `/32` block, so they don't show up as changes.

Rules are keyed by resource type and API version range. Every rule has an ID, which every finding names.

Errors found by a plugin fail the plan only for the resource types you list in `enforced_types` (see [Enforced and advisory plugins](#enforced-and-advisory-plugins)); everywhere else they are warnings, so upgrading the provider never makes a plan fail because a plugin was added or changed.

## Enable resource plugins

Resource plugins are off by default. Enable them in the provider block, or set the `ARM_ENABLE_RESOURCE_PLUGINS` environment variable to `true`:

```hcl
provider "azapi" {
  resource_plugins = {
    enabled = true
  }
}
```

This turns on plan-time diagnostics only, all reported as warnings. To make a type's errors fail the plan, list it in `enforced_types`:

```hcl
provider "azapi" {
  resource_plugins = {
    enabled        = true
    enforced_types = ["Microsoft.Storage/storageAccounts"]
  }
}
```

A plugin can change what Terraform does to a resource in three ways, called effects:

| Effect | What the plugin does |
|---|---|
| `replace` | Plans replacing the resource when a change cannot be applied in place. `terraform apply` deletes the resource and creates it again. |
| `request` | Changes the request sent to Azure, for example resending child resources the configuration omits, or sending `null` to clear a removed property. |
| `drift` | Treats a value Azure writes differently, e.g. in another letter case, as the configured value. |

An effect applies to a resource only when all of these hold:

1. The provider allows the effect for the resource type in `resource_plugins.allowed_effects`.
2. The resource sets `resource_plugin = "full"`.
3. The plugin is verified with the resource's API version (see below). `enforced_types` is not required.

```hcl
provider "azapi" {
  resource_plugins = {
    enabled = true
    allowed_effects = {
      "Microsoft.KeyVault/vaults" = ["request", "drift"]
    }
  }
}

resource "azapi_resource" "vault" {
  type            = "Microsoft.KeyVault/vaults@2025-05-01"
  resource_plugin = "full"
  # ...
}
```

| `resource_plugin` | Diagnostics | `replace`, `request`, `drift` |
|---|---|---|
| `inherit` (default) | yes | no |
| `full` | yes | the effects the provider allows for the type, when the plugin is verified with the API version |
| `off` | no | no |

When a resource sets `full` but an effect does not apply, the plan shows a warning on `resource_plugin` that lists the rules that do not run and why. Changing `resource_plugin` alone never sends a request to Azure or replaces the resource: the setting applies from the next change that sends a request. Plugins check a resource only when the plan sends a request to Azure (on create, or when the plan updates the resource), so a plan without changes stays quiet; they check the `type` and `body` the request sends, so an API version change is checked against the new version. Request rules that clear a removed property, such as those of `Microsoft.Authorization/roleAssignments`, only clear what an earlier apply with `resource_plugin = "full"` sent: after switching a resource to `full`, removing a property clears it once an apply has sent it. A module can expose `resource_plugin` as a variable that defaults to `inherit`, so the root module decides both the types and the resources that get effects.

To turn off single rules, list their IDs per resource type in `resource_plugins.disabled_rules`:

```hcl
provider "azapi" {
  resource_plugins = {
    enabled = true
    disabled_rules = {
      "Microsoft.Storage/storageAccounts" = ["validate:properties.networkAcls.ipRules[].value"]
    }
  }
}
```

Rule IDs are a stable contract: a provider release keeps the IDs of existing rules. The provider rejects a rule ID that the plugin for a type does not have, so a typo never leaves a rule running, and a type listed twice in different letter case. A type no plugin covers is only a warning, so a configuration stays valid across provider versions that add or remove plugins. An unknown value in `resource_plugins` (for example one computed from a resource) turns plugins off with a warning.

### Enforced and advisory plugins

A plugin is verified with an API version when its rules were confirmed against the live API with that exact version; the versions are listed for each type below. For those API versions, its effects can apply, and its errors fail the plan when the type is in `enforced_types`; otherwise they are warnings saying that the type is not enforced. For every other API version, and for every API version of an advisory plugin, errors are reported as warnings and effects never apply, because the behavior they rely on is not confirmed for those versions. Some findings are warnings in either case. Preview API versions are covered only where the reference below says so.

A replacement is reported as a warning naming the property that caused it, because Terraform shows `body`, a single attribute, as the attribute that forces replacement. To keep a resource from being deleted, set `lifecycle { prevent_destroy = true }`. Request changes are reported as a warning in the plan, listing the properties the request will send beyond `body`.

### Values Azure has

Plan-time checks and replacement decisions also see values from the last read of the resource for the properties a plugin needs, such as a Key Vault retention period set outside Terraform. So adding a property to the configuration with the value the resource already has, or the value Azure uses when it is omitted, does not plan a replacement. When those values are not available, for example after a provider upgrade changed the rules, a check that needs them is skipped until the next refresh: missing data never plans a replacement. With `terraform plan -refresh=false`, the values can be stale. A value that differs from the current one only in letter case, or that is equivalent to it as described under Drift, does not count as a change. A property removed from the configuration, or set to `null`, leaves the value Azure has alone and plans no replacement. An explicit `null` stays in the configuration, though: unless `ignore_null_property = true`, the next refresh writes the value Azure kept into the state, and every later plan shows an update.

Properties listed in `ignore_body_changes` never decide a replacement; on update, checks see the value Azure has, which is what the update sends. Properties set in `sensitive_body` count as set, but their values are not checked, also where `body` sets them too. A change of a property listed in `replace_triggers_refs` replaces the resource even when a drift rule treats the new value as the same as the old one.

### Other settings

Setting `schema_validation_enabled = false` on a resource also turns off its plugin validation: the rules listed under Validation below. Other rules still apply. Plugins run when the plan is computed, after the embedded schema checks, so a configuration with schema errors reports those first, and plugin findings appear once they are fixed. `terraform validate` never runs plugins.

## Covered resource types

Replacement, request adjustments and drift below apply only to resources that get those effects, as described under [Enable resource plugins](#enable-resource-plugins). The [rule reference](#rule-reference) lists the ID and effect of every rule.

### Microsoft.Authorization/roleAssignments (API versions 2020-04-01-preview and later, advisory)

Validation:

- `name`: a UUID.
- `properties.principalId`: a UUID.
- `properties.roleDefinitionId`: the resource ID of a role definition.
- `properties.principalType`: warns on a value the API version does not define (`User`, `Group`, `ServicePrincipal`, `ForeignGroup`; `Device` from 2020-10-01-preview; `AgentUser` and `AgentServicePrincipal` from 2022-04-01).
- `properties.description` and `properties.condition`: not empty.
- `properties.conditionVersion`: `2.0`.

Plan-time checks:

- `properties.conditionVersion` requires `properties.condition`.
- Warning, whenever `properties.delegatedManagedIdentityResourceId` is set: if it names an identity in another tenant, Azure returns 404 when reading the role assignment unless the request names that tenant, and Terraform drops the role assignment from state. Set `read_query_parameters = { tenantId = ["<identity tenant ID>"] }` in that case. The plugin cannot tell which tenant the identity is in, so the warning also appears for an identity in the same tenant.

Replacement:

- Changes to `properties.principalId`, other than in letter case.

Request adjustments:

- An update sends `null` for `properties.description`, `properties.condition` and `properties.conditionVersion` when the configuration set them in an earlier apply, no longer sets them, and the role assignment still has them, so removing them from the configuration clears them in Azure. A value set outside Terraform, or brought into state by import, is kept.

Drift:

- `properties.principalId` is compared case-insensitively.

### Microsoft.FileShares/fileShares (API versions 2026-06-01 and later, verified with 2026-06-01)

Validation:

- `properties.provisionedStorageGiB`: at least 32.
- `properties.publicAccessProperties.allowedSubnets`: each element is a subnet resource ID.

Plan-time checks:

- `properties`, `properties.protocol` and `properties.provisionedStorageGiB` cannot be removed once set.
- Warning: decreasing `properties.provisionedIOPerSec` from 6000 to 3000 or `properties.provisionedThroughputMiBPerSec` from 200 to 100 may be accepted but not applied in place: within 24 hours of an increase, Azure keeps the higher value.

### Microsoft.KeyVault/vaults (API versions 2019-09-01 and later, verified with 2025-05-01)

Validation:

- `name`: 3-24 characters; starts with a letter, ends with a letter or digit, and contains only letters, digits and non-consecutive hyphens.
- `properties.softDeleteRetentionInDays`: a whole number from 7 to 90.
- `properties.enablePurgeProtection`: only `true` is accepted. Omit the property to leave purge protection disabled.
- `properties.sku.family`, `properties.networkAcls.defaultAction` and `properties.networkAcls.bypass`: warns on a value the API version does not define.
- `properties.networkAcls.ipRules[*].value`: a public IPv4 address or public IPv4 CIDR block. Private ranges (10.x, 172.16-31.x, 192.168.x) are rejected, as Azure does.
- `properties.networkAcls.virtualNetworkRules[*].id`: a subnet resource ID.
- `properties.accessPolicies`: at most 1024 entries. `properties.accessPolicies[*].objectId`: a UUID.
- `properties.accessPolicies[*].permissions.keys`, `.secrets`, `.certificates` and `.storage`: warns on a Key Vault permission the API version does not define, compared case-insensitively. `all` and the key permissions `release`, `rotate`, `getrotationpolicy` and `setrotationpolicy` are accepted in every version, although some versions do not define them.

Plan-time checks:

- Changing `properties.softDeleteRetentionInDays` after it has been set is rejected; the retention period of a vault is fixed. This also applies when the retention was set outside the configuration.
- Warning: `properties.accessPolicies` are ignored by Azure when `properties.enableRbacAuthorization` is `true`.

Request adjustments:

- The Key Vault API rejects a request without `properties.accessPolicies` for a vault that does not use RBAC authorization. When `body` omits it, the provider sends an empty list on create and the vault's current access policies on update, for RBAC vaults too, so policies managed outside the resource are kept. Set `accessPolicies = []` to remove all access policies.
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

### Microsoft.KeyVault/vaults/accessPolicies (API versions 2016-10-01 and later, verified with 2026-05-15)

Plan-time checks:

- Every `azapi_resource` of this type gets an error, which fails the plan when the type is in `enforced_types` and the API version is verified, and is a warning otherwise. The API has only a PUT for access policies, no GET or DELETE, so `azapi_resource` would retry reading them after the PUT until the create timeout. Set the access policies in `properties.accessPolicies` of the `Microsoft.KeyVault/vaults` resource instead. The list replaces the vault's access policies, so include every policy the vault should have:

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

- `sku.tier` and `sku.family`: warns on a value the API version does not define.
- `properties.expressRoutePort.id`: an ExpressRoute port resource ID.

Plan-time checks:

- `properties.serviceProviderProperties` cannot be set together with `properties.expressRoutePort` or `properties.bandwidthInGbps`.
- `properties.serviceProviderProperties` requires `serviceProviderName`, `peeringLocation` and `bandwidthInMbps`; `properties.expressRoutePort` requires `properties.bandwidthInGbps`.
- `sku.family` cannot be `MeteredData` when `sku.tier` is `Basic` or `Local`, on create. When the configuration omits them, `sku.tier` is taken to be `Standard` and `sku.family` `UnlimitedData`, as Azure assumes; these defaults also apply to the `sku.family` replacement below when the circuit's values are not known.
- From API version 2025-09-01: a `MultiCloud` circuit requires `properties.partnerAccountId` or `properties.activationKey`, on create.
- Changing `serviceProviderName`, `peeringLocation` or `properties.expressRoutePort.id`, decreasing `bandwidthInMbps`, or changing `sku.family` from `UnlimitedData` to `MeteredData`, plans a replacement.
- Warning, from API version 2021-08-01: `properties.authorizationKey` is not applied when the circuit is created. Apply again after creation to set it.

Request adjustments:

- An update resends the circuit's current `properties.peerings` and `properties.authorizations` when `body` omits them, so peerings and authorizations managed as separate resources are kept.

Drift:

- `serviceProviderName` and `peeringLocation` are compared case-insensitively.

### Microsoft.Storage/storageAccounts (API versions 2023-05-01 and later, verified with 2025-06-01)

Validation:

- `properties.networkAcls.ipRules[*].value`: a public IPv4 address, or a public IPv4 CIDR block with a prefix of /30 or shorter.
- `properties.networkAcls.virtualNetworkRules[*].id`: a subnet resource ID. `properties.networkAcls.resourceAccessRules[*].resourceId`: a resource ID; `.tenantId`: warns unless it is a UUID, as Azure accepts any value.
- `properties.encryption.identity.userAssignedIdentity`: a user-assigned identity resource ID. `properties.encryption.keyvaultproperties.keyvaulturi`: an `https` URL.
- `properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainGuid`: warns unless it is a UUID, as Azure accepts any value.
- `kind`, `sku.name`, `properties.allowedCopyScope`, `properties.dnsEndpointType`, `properties.minimumTlsVersion`, `properties.publicNetworkAccess`, `properties.routingPreference.routingChoice`, `properties.sasPolicy.expirationAction`, the queue and table `keyType`, `properties.immutableStorageWithVersioning.immutabilityPolicy.state`, and `properties.azureFilesIdentityBasedAuthentication.defaultSharePermission` and `.directoryServiceOptions`: warns on a value the API version does not define, for example `StandardV2_LRS` as `sku.name` with an API version that predates it. `properties.networkAcls.bypass`: warns on items of the comma-separated list the API version does not define.

Plan-time checks:

- `properties.accessTier` requires `kind` `BlobStorage`, `FileStorage` or `StorageV2`.
- `properties.isHnsEnabled = true` requires a `Standard` `BlobStorage` or `StorageV2` account, or a `BlockBlobStorage` account.
- `properties.isNfsV3Enabled = true` requires `isHnsEnabled = true`.
- `properties.enableExtendedGroups = true` requires `isNfsV3Enabled = true`. Warning: it is also expected with `supportsHttpsTrafficOnly = false`, as NFSv3 needs secure transfer disabled, but Azure accepts it without.
- `properties.largeFileSharesState = Enabled` requires `kind` `FileStorage` or `StorageV2`.
- `properties.encryption.requireInfrastructureEncryption = true` requires a `StorageV2` account, or a `Premium` `BlockBlobStorage` or `FileStorage` account.
- `properties.encryption.services.queue.keyType` and `.table.keyType` cannot be `Account` when `kind` is `Storage`.
- `properties.encryption.keySource = Microsoft.Keyvault` requires a `StorageV2` account or a `Premium` account.
- `properties.encryption.identity.userAssignedIdentity`, with `properties.encryption.keySource = Microsoft.Keyvault`, requires an `identity.type` that includes `UserAssigned`.
- `properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions = AD` requires `activeDirectoryProperties` `domainName`, `domainGuid`, `azureStorageSid`, `domainSid`, `forestName` and `netBiosDomainName`.
- `properties.immutableStorageWithVersioning.immutabilityPolicy.state` must start as `Disabled` or `Unlocked`, and only `Unlocked` can change to `Locked`. A `Locked` policy is permanent: any change of its state is rejected.
- Changing `kind` to the retired `Storage` or `BlobStorage` kinds is rejected.
- Warning: `properties.minimumTlsVersion` `TLS1_0` and `TLS1_1` are retired. Azure still accepts them, and new accounts default to `TLS1_0`.
- Warning: removing `properties.sasPolicy` from the configuration does not remove the SAS policy from the account.

Replacement:

- Changes to `extendedLocation.name`, `properties.isHnsEnabled`, `properties.isNfsV3Enabled`, `properties.dnsEndpointType`, `properties.encryption.requireInfrastructureEncryption`, and the queue and table `keyType`. Adding one of these properties to the configuration replaces the account only when the value differs from the account's. When Azure does not report the property, the account's value is taken to be `Standard` for `dnsEndpointType`, `Service` for the `keyType`s, and `false` for `isHnsEnabled`, `isNfsV3Enabled` and `requireInfrastructureEncryption`.
- A `kind` change other than `Storage` or `BlobStorage` to `StorageV2`.
- A `sku.name` tier change (`Standard` / `Premium`), or a replication change across the zonal boundary (for example `LRS` to `ZRS`, which Azure migrates only through the `startAccountMigration` action).

Request adjustments:

- An update omits `properties.encryption.requireInfrastructureEncryption` when its value is the same as the account's (`false` when Azure does not report it), or `null`: Azure keeps the account's value, and rejects an update that sends the property, even unchanged, as read-only when the account was created without it. A change of the value replaces the account (see Replacement); when the replacement does not run, because its `force_new` rule is disabled or `replace` is not an allowed effect, the update sends the change and Azure rejects it as read-only.

Drift:

- `properties.networkAcls.bypass` is compared as a comma-separated set, ignoring order and case.
- `extendedLocation.name` is compared as a location name, ignoring case and spaces.

## Rule reference

Generated from the plugins built into the provider. Use a rule ID in `resource_plugins.disabled_rules` to turn the rule off.

<!-- BEGIN GENERATED RULE REFERENCE: go generate -->

### Microsoft.Authorization/roleAssignments

API versions 2020-04-01-preview and later, previews included. Advisory: errors are reported as warnings, and replacement, request and drift rules do not run.

| Rule ID | Effect | Path | Rule |
|---|---|---|---|
| `validate:name` | diagnostics | `name` | is validated |
| `validate:properties.condition` | diagnostics | `properties.condition` | is validated |
| `validate:properties.conditionVersion` | diagnostics | `properties.conditionVersion` | must be one of [2.0] |
| `validate:properties.description` | diagnostics | `properties.description` | is validated |
| `validate:properties.principalId` | diagnostics | `properties.principalId` | is validated |
| `validate:properties.principalType` | diagnostics | `properties.principalType` | warns on values the API definition does not list |
| `validate:properties.roleDefinitionId` | diagnostics | `properties.roleDefinitionId` | is validated |
| `force_new:properties.principalId` | replace | `properties.principalId` | cannot be changed in place, so a change replaces the resource |
| `requirement:properties.conditionVersion` | diagnostics | `properties.conditionVersion` | error: requires `properties.condition` |
| `requirement:properties.delegatedManagedIdentityResourceId` | diagnostics | `properties.delegatedManagedIdentityResourceId` | warning: needs read_query_parameters = { tenantId = ["<identity tenant ID>"] } when the identity is in another tenant; without it, Azure returns 404 when reading the role assignment and Terraform drops it from state |
| `clear_on_remove:properties.description` | request | `properties.description` | removing it from the configuration sends null to clear it |
| `clear_on_remove:properties.condition` | request | `properties.condition` | removing it from the configuration sends null to clear it |
| `clear_on_remove:properties.conditionVersion` | request | `properties.conditionVersion` | removing it from the configuration sends null to clear it |
| `equivalent:properties.principalId` | drift | `properties.principalId` | a remote value written differently counts as the configured value |

### Microsoft.FileShares/fileShares

API versions 2026-06-01 and later, stable only. Verified with API version 2026-06-01: there, errors fail the plan when the type is in `enforced_types`, and replacement, request and drift rules can run with `resource_plugin = "full"`. Advisory for the other API versions.

| Rule ID | Effect | Path | Rule |
|---|---|---|---|
| `validate:properties.provisionedStorageGiB` | diagnostics | `properties.provisionedStorageGiB` | is validated |
| `validate:properties.publicAccessProperties.allowedSubnets[]` | diagnostics | `properties.publicAccessProperties.allowedSubnets[]` | is validated |
| `transition:properties` | diagnostics | `properties` | cannot be removed once set |
| `transition:properties.protocol` | diagnostics | `properties.protocol` | cannot be removed once set |
| `transition:properties.provisionedIOPerSec` | diagnostics | `properties.provisionedIOPerSec` | may be accepted but not applied in place: within 24 hours of an increase, Azure keeps the higher value |
| `transition:properties.provisionedStorageGiB` | diagnostics | `properties.provisionedStorageGiB` | cannot be removed once set |
| `transition:properties.provisionedThroughputMiBPerSec` | diagnostics | `properties.provisionedThroughputMiBPerSec` | may be accepted but not applied in place: within 24 hours of an increase, Azure keeps the higher value |

### Microsoft.KeyVault/vaults

API versions 2019-09-01 and later, stable only. Verified with API version 2025-05-01: there, errors fail the plan when the type is in `enforced_types`, and replacement, request and drift rules can run with `resource_plugin = "full"`. Advisory for the other API versions.

| Rule ID | Effect | Path | Rule |
|---|---|---|---|
| `validate:name` | diagnostics | `name` | is validated |
| `validate:properties.accessPolicies` | diagnostics | `properties.accessPolicies` | is validated |
| `validate:properties.accessPolicies[].objectId` | diagnostics | `properties.accessPolicies[].objectId` | is validated |
| `validate:properties.accessPolicies[].permissions.certificates[]` | diagnostics | `properties.accessPolicies[].permissions.certificates[]` | warns on values the API definition does not list |
| `validate:properties.accessPolicies[].permissions.keys[]` | diagnostics | `properties.accessPolicies[].permissions.keys[]` | warns on values the API definition does not list |
| `validate:properties.accessPolicies[].permissions.secrets[]` | diagnostics | `properties.accessPolicies[].permissions.secrets[]` | warns on values the API definition does not list |
| `validate:properties.accessPolicies[].permissions.storage[]` | diagnostics | `properties.accessPolicies[].permissions.storage[]` | warns on values the API definition does not list |
| `validate:properties.enablePurgeProtection` | diagnostics | `properties.enablePurgeProtection` | is validated |
| `validate:properties.networkAcls.bypass` | diagnostics | `properties.networkAcls.bypass` | warns on values the API definition does not list |
| `validate:properties.networkAcls.defaultAction` | diagnostics | `properties.networkAcls.defaultAction` | warns on values the API definition does not list |
| `validate:properties.networkAcls.ipRules[].value` | diagnostics | `properties.networkAcls.ipRules[].value` | is validated |
| `validate:properties.networkAcls.virtualNetworkRules[].id` | diagnostics | `properties.networkAcls.virtualNetworkRules[].id` | is validated |
| `validate:properties.sku.family` | diagnostics | `properties.sku.family` | warns on values the API definition does not list |
| `validate:properties.softDeleteRetentionInDays` | diagnostics | `properties.softDeleteRetentionInDays` | is validated |
| `requirement:properties.accessPolicies` | diagnostics | `properties.accessPolicies` | warning: is ignored by Azure when `properties.enableRbacAuthorization` is true |
| `transition:properties.softDeleteRetentionInDays` | diagnostics | `properties.softDeleteRetentionInDays` | cannot change from {from} to {to}: the retention period is fixed once set; create a new vault to use a different period |
| `preserve_children:properties.accessPolicies` | request | `properties.accessPolicies` | an update that omits it resends the value Azure has |
| `omit_on_update:properties.createMode` | request | `properties.createMode` | is sent only on create |
| `required_on_create:properties.accessPolicies` | request | `properties.accessPolicies` | a create request that omits it sends a list |
| `equivalent:properties.accessPolicies[].permissions.certificates` | drift | `properties.accessPolicies[].permissions.certificates` | a remote value written differently counts as the configured value |
| `equivalent:properties.accessPolicies[].permissions.keys` | drift | `properties.accessPolicies[].permissions.keys` | a remote value written differently counts as the configured value |
| `equivalent:properties.accessPolicies[].permissions.secrets` | drift | `properties.accessPolicies[].permissions.secrets` | a remote value written differently counts as the configured value |
| `equivalent:properties.accessPolicies[].permissions.storage` | drift | `properties.accessPolicies[].permissions.storage` | a remote value written differently counts as the configured value |
| `equivalent:properties.networkAcls.bypass` | drift | `properties.networkAcls.bypass` | a remote value written differently counts as the configured value |
| `equivalent:properties.networkAcls.defaultAction` | drift | `properties.networkAcls.defaultAction` | a remote value written differently counts as the configured value |
| `equivalent:properties.networkAcls.ipRules[].value` | drift | `properties.networkAcls.ipRules[].value` | a remote value written differently counts as the configured value |
| `equivalent:properties.networkAcls.virtualNetworkRules[].id` | drift | `properties.networkAcls.virtualNetworkRules[].id` | a remote value written differently counts as the configured value |
| `equivalent:properties.sku.name` | drift | `properties.sku.name` | a remote value written differently counts as the configured value |
| `list_keys:properties.networkAcls.ipRules` | drift | `properties.networkAcls.ipRules` | items match by value |
| `list_keys:properties.networkAcls.virtualNetworkRules` | drift | `properties.networkAcls.virtualNetworkRules` | items match by id |

### Microsoft.KeyVault/vaults/accessPolicies

API versions 2016-10-01 and later, previews included. Verified with API version 2026-05-15: there, errors fail the plan when the type is in `enforced_types`, and replacement, request and drift rules can run with `resource_plugin = "full"`. Advisory for the other API versions.

| Rule ID | Effect | Path | Rule |
|---|---|---|---|
| `unsupported` | diagnostics | `type` | is not supported by azapi_resource: the API has no GET or DELETE for access policies, so azapi_resource would retry reading them after the PUT until the create timeout. Set the access policies in `properties.accessPolicies` of the Microsoft.KeyVault/vaults resource instead |

### Microsoft.Network/expressRouteCircuits

API versions 2018-08-01 and later, stable only. Advisory: errors are reported as warnings, and replacement, request and drift rules do not run.

| Rule ID | Effect | Path | API versions | Rule |
|---|---|---|---|---|
| `validate:properties.expressRoutePort.id` | diagnostics | `properties.expressRoutePort.id` | all | is validated |
| `validate:sku.family` | diagnostics | `sku.family` | all | warns on values the API definition does not list |
| `validate:sku.tier` | diagnostics | `sku.tier` | all | warns on values the API definition does not list |
| `force_new:properties.serviceProviderProperties.serviceProviderName` | replace | `properties.serviceProviderProperties.serviceProviderName` | all | cannot be changed in place, so a change replaces the resource |
| `force_new:properties.serviceProviderProperties.peeringLocation` | replace | `properties.serviceProviderProperties.peeringLocation` | all | cannot be changed in place, so a change replaces the resource |
| `force_new:properties.expressRoutePort.id` | replace | `properties.expressRoutePort.id` | all | cannot be changed in place, so a change replaces the resource |
| `requirement:properties.serviceProviderProperties` | diagnostics | `properties.serviceProviderProperties` | all | error: cannot be set together with `properties.expressRoutePort`, `properties.bandwidthInGbps` |
| `requirement:properties.serviceProviderProperties.serviceProviderName` | diagnostics | `properties.serviceProviderProperties.serviceProviderName` | all | error: must be set when `properties.serviceProviderProperties` is set |
| `requirement:properties.serviceProviderProperties.peeringLocation` | diagnostics | `properties.serviceProviderProperties.peeringLocation` | all | error: must be set when `properties.serviceProviderProperties` is set |
| `requirement:properties.serviceProviderProperties.bandwidthInMbps` | diagnostics | `properties.serviceProviderProperties.bandwidthInMbps` | all | error: must be set when `properties.serviceProviderProperties` is set |
| `requirement:properties.bandwidthInGbps` | diagnostics | `properties.bandwidthInGbps` | all | error: must be set when `properties.expressRoutePort` is set |
| `requirement:sku.family` | diagnostics | `sku.family` | all | error: cannot be `MeteredData` when `sku.tier` is `{sku.tier}` |
| `transition:properties.serviceProviderProperties.bandwidthInMbps:replace` | replace | `properties.serviceProviderProperties.bandwidthInMbps` | all | cannot decrease from {from} to {to} in place, so the resource must be replaced |
| `transition:sku.family:replace` | replace | `sku.family` | all | cannot change from {from} to {to} in place, so the resource must be replaced |
| `preserve_children:properties.peerings` | request | `properties.peerings` | all | an update that omits it resends the value Azure has |
| `preserve_children:properties.authorizations` | request | `properties.authorizations` | all | an update that omits it resends the value Azure has |
| `equivalent:properties.serviceProviderProperties.peeringLocation` | drift | `properties.serviceProviderProperties.peeringLocation` | all | a remote value written differently counts as the configured value |
| `equivalent:properties.serviceProviderProperties.serviceProviderName` | drift | `properties.serviceProviderProperties.serviceProviderName` | all | a remote value written differently counts as the configured value |
| `transition:properties.authorizationKey` | diagnostics | `properties.authorizationKey` | from 2021-08-01 | is not applied when the circuit is created; apply again after creation to set it |
| `requirement:properties.partnerAccountId` | diagnostics | `properties.partnerAccountId` | from 2025-09-01 | error: or `properties.activationKey` must be set when `sku.tier` is `MultiCloud` |

### Microsoft.Storage/storageAccounts

API versions 2023-05-01 and later, stable only. Verified with API version 2025-06-01: there, errors fail the plan when the type is in `enforced_types`, and replacement, request and drift rules can run with `resource_plugin = "full"`. Advisory for the other API versions.

| Rule ID | Effect | Path | Rule |
|---|---|---|---|
| `validate:kind` | diagnostics | `kind` | warns on values the API definition does not list |
| `validate:properties.allowedCopyScope` | diagnostics | `properties.allowedCopyScope` | warns on values the API definition does not list |
| `validate:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainGuid` | diagnostics | `properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainGuid` | is validated, as a warning |
| `validate:properties.azureFilesIdentityBasedAuthentication.defaultSharePermission` | diagnostics | `properties.azureFilesIdentityBasedAuthentication.defaultSharePermission` | warns on values the API definition does not list |
| `validate:properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions` | diagnostics | `properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions` | warns on values the API definition does not list |
| `validate:properties.dnsEndpointType` | diagnostics | `properties.dnsEndpointType` | warns on values the API definition does not list |
| `validate:properties.encryption.identity.userAssignedIdentity` | diagnostics | `properties.encryption.identity.userAssignedIdentity` | is validated |
| `validate:properties.encryption.keyvaultproperties.keyvaulturi` | diagnostics | `properties.encryption.keyvaultproperties.keyvaulturi` | is validated |
| `validate:properties.encryption.services.queue.keyType` | diagnostics | `properties.encryption.services.queue.keyType` | warns on values the API definition does not list |
| `validate:properties.encryption.services.table.keyType` | diagnostics | `properties.encryption.services.table.keyType` | warns on values the API definition does not list |
| `validate:properties.immutableStorageWithVersioning.immutabilityPolicy.state` | diagnostics | `properties.immutableStorageWithVersioning.immutabilityPolicy.state` | warns on values the API definition does not list |
| `validate:properties.minimumTlsVersion` | diagnostics | `properties.minimumTlsVersion` | warns on values the API definition does not list |
| `validate:properties.networkAcls.bypass` | diagnostics | `properties.networkAcls.bypass` | warns on ","-separated values the API definition does not list |
| `validate:properties.networkAcls.ipRules[].value` | diagnostics | `properties.networkAcls.ipRules[].value` | is validated |
| `validate:properties.networkAcls.resourceAccessRules[].resourceId` | diagnostics | `properties.networkAcls.resourceAccessRules[].resourceId` | is validated |
| `validate:properties.networkAcls.resourceAccessRules[].tenantId` | diagnostics | `properties.networkAcls.resourceAccessRules[].tenantId` | is validated, as a warning |
| `validate:properties.networkAcls.virtualNetworkRules[].id` | diagnostics | `properties.networkAcls.virtualNetworkRules[].id` | is validated |
| `validate:properties.publicNetworkAccess` | diagnostics | `properties.publicNetworkAccess` | warns on values the API definition does not list |
| `validate:properties.routingPreference.routingChoice` | diagnostics | `properties.routingPreference.routingChoice` | warns on values the API definition does not list |
| `validate:properties.sasPolicy.expirationAction` | diagnostics | `properties.sasPolicy.expirationAction` | warns on values the API definition does not list |
| `validate:sku.name` | diagnostics | `sku.name` | warns on values the API definition does not list |
| `force_new:extendedLocation.name` | replace | `extendedLocation.name` | cannot be changed in place, so a change replaces the resource |
| `force_new:properties.isHnsEnabled` | replace | `properties.isHnsEnabled` | cannot be changed in place, so a change replaces the resource |
| `force_new:properties.isNfsV3Enabled` | replace | `properties.isNfsV3Enabled` | cannot be changed in place, so a change replaces the resource |
| `force_new:properties.dnsEndpointType` | replace | `properties.dnsEndpointType` | cannot be changed in place, so a change replaces the resource |
| `force_new:properties.encryption.requireInfrastructureEncryption` | replace | `properties.encryption.requireInfrastructureEncryption` | cannot be changed in place, so a change replaces the resource |
| `force_new:properties.encryption.services.queue.keyType` | replace | `properties.encryption.services.queue.keyType` | cannot be changed in place, so a change replaces the resource |
| `force_new:properties.encryption.services.table.keyType` | replace | `properties.encryption.services.table.keyType` | cannot be changed in place, so a change replaces the resource |
| `requirement:properties.accessTier` | diagnostics | `properties.accessTier` | error: cannot be set when `kind` is "{kind}": it is only available for kinds [BlobStorage, FileStorage, StorageV2] |
| `requirement:properties.isHnsEnabled` | diagnostics | `properties.isHnsEnabled` | error: cannot be true for a {sku.name} {kind} account: hierarchical namespace needs a Standard BlobStorage or StorageV2 account, or a BlockBlobStorage account |
| `requirement:properties.isNfsV3Enabled:hns` | diagnostics | `properties.isNfsV3Enabled` | error: cannot be true unless `properties.isHnsEnabled` is true |
| `requirement:properties.enableExtendedGroups:nfs` | diagnostics | `properties.enableExtendedGroups` | error: cannot be true unless `properties.isNfsV3Enabled` is true |
| `requirement:properties.enableExtendedGroups:https` | diagnostics | `properties.enableExtendedGroups` | warning: should not be true unless `properties.supportsHttpsTrafficOnly` is false (it defaults to true): Azure accepts the combination, but NFSv3 needs secure transfer disabled |
| `requirement:properties.largeFileSharesState` | diagnostics | `properties.largeFileSharesState` | error: cannot be Enabled when `kind` is "{kind}": large file shares are only available for kinds [FileStorage, StorageV2] |
| `requirement:properties.encryption.requireInfrastructureEncryption` | diagnostics | `properties.encryption.requireInfrastructureEncryption` | error: cannot be true for a {sku.name} {kind} account: infrastructure encryption needs a StorageV2 account, or a Premium BlockBlobStorage or FileStorage account |
| `requirement:properties.encryption.services.queue.keyType` | diagnostics | `properties.encryption.services.queue.keyType` | error: cannot be Account when `kind` is "Storage" |
| `requirement:properties.encryption.services.table.keyType` | diagnostics | `properties.encryption.services.table.keyType` | error: cannot be Account when `kind` is "Storage" |
| `requirement:properties.encryption.keySource` | diagnostics | `properties.encryption.keySource` | error: cannot be Microsoft.Keyvault for a {sku.name} {kind} account: customer-managed keys need a StorageV2 account or a Premium account |
| `requirement:properties.encryption.identity.userAssignedIdentity` | diagnostics | `properties.encryption.identity.userAssignedIdentity` | error: requires `identity.type` to include UserAssigned, got "{identity.type}" |
| `requirement:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainName` | diagnostics | `properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainName` | error: must be set when `properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions` is AD |
| `requirement:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainGuid` | diagnostics | `properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainGuid` | error: must be set when `properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions` is AD |
| `requirement:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.azureStorageSid` | diagnostics | `properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.azureStorageSid` | error: must be set when `properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions` is AD |
| `requirement:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainSid` | diagnostics | `properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainSid` | error: must be set when `properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions` is AD |
| `requirement:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.forestName` | diagnostics | `properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.forestName` | error: must be set when `properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions` is AD |
| `requirement:properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.netBiosDomainName` | diagnostics | `properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.netBiosDomainName` | error: must be set when `properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions` is AD |
| `transition:kind` | diagnostics | `kind` | cannot change from {from} to {to}: Azure has retired the {to} kind and no longer provisions it |
| `transition:kind:replace` | replace | `kind` | may change, which requires replacing the resource unless it is an upgrade from Storage or BlobStorage to StorageV2; cannot change from {from} to {to} in place, so the resource must be replaced |
| `transition:properties.immutableStorageWithVersioning.immutabilityPolicy.state` | diagnostics | `properties.immutableStorageWithVersioning.immutabilityPolicy.state` | must be Disabled or Unlocked when the policy is first set, got "{to}"; set Unlocked first, then Locked; cannot change from Locked to {to}: a locked policy is permanent; cannot change from {from} to Locked: only an Unlocked policy can be locked |
| `transition:properties.sasPolicy` | diagnostics | `properties.sasPolicy` | is removed from the configuration, but Azure keeps the existing SAS policy: it cannot be removed once set |
| `retired:properties.minimumTlsVersion` | diagnostics | `properties.minimumTlsVersion` | warning: TLS1_0, TLS1_1 retired: Azure Storage no longer supports TLS 1.0 and 1.1; use TLS1_2 |
| `sku_change` | replace | `sku.name` | a tier change, or a replication change across the zonal boundary, replaces the account |
| `omit_on_update:properties.encryption.requireInfrastructureEncryption` | request | `properties.encryption.requireInfrastructureEncryption` | is sent on update only when it differs from the value Azure has |
| `equivalent:extendedLocation.name` | drift | `extendedLocation.name` | a remote value written differently counts as the configured value |
| `equivalent:properties.networkAcls.bypass` | drift | `properties.networkAcls.bypass` | a remote value written differently counts as the configured value |

<!-- END GENERATED RULE REFERENCE -->

## Example

```hcl
provider "azapi" {
  resource_plugins = {
    enabled = true
  }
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
letters, digits and non-consecutive hyphens, got "kv--example". (rule
`validate:name`)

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

`properties.softDeleteRetentionInDays` must be between 7 and 90, got 100. (rule
`validate:properties.softDeleteRetentionInDays`)

Reported by the azapi resource plugin for Microsoft.KeyVault/vaults.
```
