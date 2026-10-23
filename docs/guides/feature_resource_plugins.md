---
layout: "azapi"
page_title: "Feature: Resource Plugins"
description: |-
  This guide covers resource plugins in the AzAPI provider: curated, per-resource-type rules that make `azapi_resource` catch invalid configuration at plan time and send the requests some APIs require.

---

Resource plugins attach curated knowledge about specific Azure resource types to `azapi_resource`. With plugins enabled, `azapi_resource` keeps its schema and its `body` attribute unchanged, and additionally:

- validates `name` and `body` values the embedded API definitions do not constrain, such as name formats, number ranges, closed value sets and UUIDs,
- rejects at plan time changes the API refuses to apply,
- plans replacement when the API cannot change a value in place,
- adjusts the request body where the API requires it.

Rules are keyed by resource type and API version range, so they apply to every API version you choose within that range.

## Enable resource plugins

Resource plugins are off by default. Enable them in the provider block, or set the `ARM_ENABLE_RESOURCE_PLUGINS` environment variable to `true`:

```hcl
provider "azapi" {
  enable_resource_plugins = true
}
```

Setting `schema_validation_enabled = false` on a resource also turns off its plugin validation.

Plugin findings are reported as errors and replacement is planned when a plugin is enforced for the resource type. An advisory plugin reports the same findings as warnings and does not plan replacement. Because `body` is a single attribute, Terraform shows `body` as the attribute that forces replacement; the provider adds a warning naming the property that caused it.

## Covered resource types

### Microsoft.KeyVault/vaults (API versions 2019-09-01 and later, enforced)

Validation:

- `name`: 3-24 characters; starts with a letter, ends with a letter or digit, and contains only letters, digits and non-consecutive hyphens.
- `properties.softDeleteRetentionInDays`: a whole number from 7 to 90.
- `properties.enablePurgeProtection`: only `true` is accepted. Omit the property to leave purge protection disabled.
- `properties.sku.family`: `A`. `properties.sku.name`: `standard` or `premium`.
- `properties.networkAcls.defaultAction`: `Allow` or `Deny`. `properties.networkAcls.bypass`: `AzureServices` or `None`.
- `properties.networkAcls.ipRules[*].value`: an IPv4 address or IPv4 CIDR block.
- `properties.accessPolicies[*].objectId`: a UUID.
- `properties.accessPolicies[*].permissions.keys`, `.secrets`, `.certificates` and `.storage`: valid Key Vault permissions, compared case-insensitively.

Plan-time checks:

- Changing `properties.softDeleteRetentionInDays` after it has been set is rejected; the retention period of a vault is fixed. This check only applies when the previous configuration set the property.

Request adjustments:

- The Key Vault API rejects a request without `properties.accessPolicies`, even for vaults that use RBAC authorization. When `body` omits it, the provider sends an empty list on create and the vault's current access policies on update, so policies managed outside the resource are kept. Set `accessPolicies = []` to remove all access policies.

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
