package services_test

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/acceptance"
	"github.com/Azure/terraform-provider-azapi/internal/acceptance/check"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

func TestAccGenericResource_resourcePluginsVaults(t *testing.T) {
	data := acceptance.BuildTestData(t, "azapi_resource", "test")
	r := GenericResource{}

	const invalid = `
      softDeleteRetentionInDays = 100
      enablePurgeProtection     = false
      accessPolicies = [{
        tenantId    = data.azapi_client_config.current.tenant_id
        objectId    = "not-a-uuid"
        permissions = { keys = ["Get", "Fly"] }
      }]
`
	const rbac = `
      enableRbacAuthorization   = true
      softDeleteRetentionInDays = 7
`
	// Lowercase enums, an IP without /32 and unordered permissions differ from
	// what Azure returns only in ways the plugin treats as equivalent, so the
	// post-apply plan is empty.
	const networkAcls = `
      networkAcls = {
        defaultAction = "deny"
        bypass        = "azureservices"
        ipRules       = [{ value = "203.0.113.4" }]
      }
`
	const policies = `
      enableRbacAuthorization   = false
      softDeleteRetentionInDays = 7
      accessPolicies = [{
        tenantId    = data.azapi_client_config.current.tenant_id
        objectId    = data.azapi_client_config.current.object_id
        permissions = { keys = ["List", "Get"] }
      }]
` + networkAcls
	const keepPolicies = `
      enableRbacAuthorization   = false
      enabledForDeployment      = true
      softDeleteRetentionInDays = 7
` + networkAcls
	const retentionChanged = `
      enableRbacAuthorization   = false
      enabledForDeployment      = true
      softDeleteRetentionInDays = 30
` + networkAcls
	data.ResourceTest(t, r, []resource.TestStep{
		{
			// Plugins are opt-in: the embedded bicep schema alone accepts this body.
			Config:             r.resourcePluginsVaults(data, false, invalid),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
		{
			Config:   r.resourcePluginsVaults(data, true, invalid),
			PlanOnly: true,
			// Findings follow rule path order.
			ExpectError: regexp.MustCompile(`(?s)not-a-uuid.*Fly.*cannot\s+be\s+false.*must\s+be\s+between\s+7\s+and\s+90`),
		},
		{
			// The API rejects a PUT without accessPolicies; the plugin sends it.
			Config: r.resourcePluginsVaults(data, true, rbac),
			Check: resource.ComposeTestCheckFunc(
				check.That(data.ResourceName).ExistsInAzure(r),
			),
		},
		{
			Config: r.resourcePluginsVaults(data, true, policies),
			Check: resource.ComposeTestCheckFunc(
				check.That(data.ResourceName).ExistsInAzure(r),
				check.That(data.ResourceName).Key("output.properties.accessPolicies.#").HasValue("1"),
			),
		},
		{
			// Updates keep the remote access policies when the body omits them.
			Config: r.resourcePluginsVaults(data, true, keepPolicies),
			Check: resource.ComposeTestCheckFunc(
				check.That(data.ResourceName).ExistsInAzure(r),
				check.That(data.ResourceName).Key("output.properties.enabledForDeployment").HasValue("true"),
				check.That(data.ResourceName).Key("output.properties.accessPolicies.#").HasValue("1"),
			),
		},
		{
			Config:      r.resourcePluginsVaults(data, true, retentionChanged),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`(?s)cannot\s+change\s+from\s+7\s+to\s+30`),
		},
	})
}

func (r GenericResource) resourcePluginsVaults(data acceptance.TestData, enabled bool, properties string) string {
	return fmt.Sprintf(`
%[2]s

%[1]s

data "azapi_client_config" "current" {}

resource "azapi_resource" "test" {
  type      = "Microsoft.KeyVault/vaults@2025-05-01"
  parent_id = azapi_resource.resourceGroup.id
  name      = "acctestkv%[3]s"
  location  = azapi_resource.resourceGroup.location
  body = {
    properties = {
      tenantId = data.azapi_client_config.current.tenant_id
      sku = {
        family = "A"
        name   = "standard"
      }
%[4]s
    }
  }
  response_export_values = ["properties.accessPolicies", "properties.enabledForDeployment"]
  resource_plugin        = "full"
}
`, r.template(data), resourcePluginsProvider(enabled, "Microsoft.KeyVault/vaults"), data.RandomString, properties)
}

func TestAccGenericResource_resourcePluginsRoleAssignments(t *testing.T) {
	data := acceptance.BuildTestData(t, "azapi_resource", "test")
	r := GenericResource{}

	// The bicep principalType union is open, so schema validation accepts any
	// string; the plugin flags it.
	const invalid = `
      principalType = "Robot"
`
	const withCondition = `
      description      = "acceptance test"
      condition        = "@Resource[Microsoft.Storage/storageAccounts/blobServices/containers:name] StringEqualsIgnoreCase 'example'"
      conditionVersion = "2.0"
`
	data.ResourceTest(t, r, []resource.TestStep{
		{
			Config:             r.resourcePluginsRoleAssignments(data, false, invalid),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
		{
			// The plugin is advisory: its findings are warnings, so the plan
			// succeeds.
			Config:             r.resourcePluginsRoleAssignments(data, true, invalid),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
		{
			Config: r.resourcePluginsRoleAssignments(data, true, withCondition),
			Check: resource.ComposeTestCheckFunc(
				check.That(data.ResourceName).ExistsInAzure(r),
				check.That(data.ResourceName).Key("output.properties.description").HasValue("acceptance test"),
			),
		},
		{
			// The plugin is advisory, so with resource_plugin = "full" its
			// clear_on_remove rules still do not run: the update omits the
			// removed properties, which leaves them on the role assignment.
			Config: r.resourcePluginsRoleAssignments(data, true, ""),
			Check: resource.ComposeTestCheckFunc(
				check.That(data.ResourceName).ExistsInAzure(r),
				check.That(data.ResourceName).Key("output.properties.description").HasValue("acceptance test"),
				check.That(data.ResourceName).Key("output.properties.condition").Exists(),
			),
		},
	})
}

func (r GenericResource) resourcePluginsRoleAssignments(data acceptance.TestData, enabled bool, properties string) string {
	return fmt.Sprintf(`
%[2]s

%[1]s

data "azapi_client_config" "current" {}

resource "azapi_resource" "test" {
  type      = "Microsoft.Authorization/roleAssignments@2022-04-01"
  parent_id = azapi_resource.resourceGroup.id
  name      = uuidv5("url", "acctest-role-assignment-%[3]s")
  body = {
    properties = {
      principalId      = data.azapi_client_config.current.object_id
      roleDefinitionId = "${data.azapi_client_config.current.subscription_resource_id}/providers/Microsoft.Authorization/roleDefinitions/2a2b9908-6ea1-4ae2-8e65-a410df84e7d1"
%[4]s
    }
  }
  response_export_values = ["properties.description", "properties.condition"]
  resource_plugin        = "full"
}
`, r.template(data), resourcePluginsProvider(enabled, "Microsoft.Authorization/roleAssignments"), data.RandomString, properties)
}

func TestAccGenericResource_resourcePluginsStorageAccounts(t *testing.T) {
	data := acceptance.BuildTestData(t, "azapi_resource", "test")
	r := GenericResource{}

	// Bicep accepts a private IP rule; the plugin rejects it, as Azure does:
	// the plugin is verified through this API version, so its findings are
	// errors.
	const invalid = `
      networkAcls = {
        defaultAction = "Allow"
        ipRules       = [{ value = "10.0.0.1", action = "Allow" }]
      }
`
	const infrastructureEncryption = `
      encryption = {
        keySource                       = "Microsoft.Storage"
        requireInfrastructureEncryption = true
        services = {
          blob = { enabled = true, keyType = "Account" }
          file = { enabled = true, keyType = "Account" }
        }
      }
`
	// The API rejects an update that sends encryption without
	// requireInfrastructureEncryption; the plugin's resend_immutable rule
	// resends the account's value.
	const encryptionWithoutInfrastructure = `
      minimumTlsVersion = "TLS1_2"
      encryption = {
        keySource = "Microsoft.Storage"
        services = {
          blob = { enabled = true, keyType = "Account" }
          file = { enabled = true, keyType = "Account" }
        }
      }
`
	// The account still has requireInfrastructureEncryption = true, which
	// cannot change in place, so the plugin plans a replacement.
	const withoutInfrastructureEncryption = `
      minimumTlsVersion = "TLS1_2"
      encryption = {
        keySource                       = "Microsoft.Storage"
        requireInfrastructureEncryption = false
        services = {
          blob = { enabled = true, keyType = "Account" }
          file = { enabled = true, keyType = "Account" }
        }
      }
`
	data.ResourceTest(t, r, []resource.TestStep{
		{
			Config:             r.resourcePluginsStorageAccounts(data, false, invalid),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
		{
			Config:      r.resourcePluginsStorageAccounts(data, true, invalid),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`must\s+not\s+be\s+a\s+private\s+\(RFC\s+1918\)\s+address`),
		},
		{
			Config: r.resourcePluginsStorageAccounts(data, true, infrastructureEncryption),
			Check: resource.ComposeTestCheckFunc(
				check.That(data.ResourceName).ExistsInAzure(r),
			),
		},
		{
			Config: r.resourcePluginsStorageAccounts(data, true, encryptionWithoutInfrastructure),
			Check: resource.ComposeTestCheckFunc(
				check.That(data.ResourceName).ExistsInAzure(r),
			),
		},
		{
			Config: r.resourcePluginsStorageAccounts(data, true, withoutInfrastructureEncryption),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(data.ResourceName, plancheck.ResourceActionReplace),
				},
			},
			Check: resource.ComposeTestCheckFunc(
				check.That(data.ResourceName).ExistsInAzure(r),
			),
		},
	})
}

func (r GenericResource) resourcePluginsStorageAccounts(data acceptance.TestData, enabled bool, properties string) string {
	return fmt.Sprintf(`
%[2]s

%[1]s

resource "azapi_resource" "test" {
  type      = "Microsoft.Storage/storageAccounts@2025-06-01"
  parent_id = azapi_resource.resourceGroup.id
  name      = "acctestsa%[3]s"
  location  = azapi_resource.resourceGroup.location
  body = {
    kind = "StorageV2"
    sku = {
      name = "Standard_LRS"
    }
    properties = {
%[4]s
    }
  }
  resource_plugin = "full"
}
`, r.template(data), resourcePluginsProvider(enabled, "Microsoft.Storage/storageAccounts"), data.RandomString, properties)
}

// resourcePluginsProvider returns a provider block that enables resource
// plugins, or not, and allows every effect for resourceType, so a resource
// with resource_plugin = "full" runs every rule its plugin is verified for.
func resourcePluginsProvider(enabled bool, resourceType string) string {
	return fmt.Sprintf(`
provider "azapi" {
  resource_plugins = {
    enabled = %t
    allowed_effects = {
      %q = ["replace", "request", "drift"]
    }
  }
}
`, enabled, resourceType)
}
