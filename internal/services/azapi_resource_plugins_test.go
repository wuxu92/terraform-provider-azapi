package services_test

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/acceptance"
	"github.com/Azure/terraform-provider-azapi/internal/acceptance/check"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

func TestAccGenericResource_resourcePluginsKeyVault(t *testing.T) {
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
	const rbacUpdated = `
      enableRbacAuthorization   = true
      enabledForDeployment      = true
      softDeleteRetentionInDays = 7
`
	const retentionChanged = `
      enableRbacAuthorization   = true
      enabledForDeployment      = true
      softDeleteRetentionInDays = 30
`
	data.ResourceTest(t, r, []resource.TestStep{
		{
			// Plugins are opt-in: the embedded bicep schema alone accepts this body.
			Config:             r.resourcePluginsKeyVault(data, false, invalid),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
		{
			Config:   r.resourcePluginsKeyVault(data, true, invalid),
			PlanOnly: true,
			// Findings follow rule path order.
			ExpectError: regexp.MustCompile(`(?s)not-a-uuid.*Fly.*cannot\s+be\s+false.*must\s+be\s+between\s+7\s+and\s+90`),
		},
		{
			// The API rejects a PUT without accessPolicies; the plugin sends it.
			Config: r.resourcePluginsKeyVault(data, true, rbac),
			Check: resource.ComposeTestCheckFunc(
				check.That(data.ResourceName).ExistsInAzure(r),
			),
		},
		{
			// Updates keep the remote access policies when the body omits them.
			Config: r.resourcePluginsKeyVault(data, true, rbacUpdated),
			Check: resource.ComposeTestCheckFunc(
				check.That(data.ResourceName).ExistsInAzure(r),
			),
		},
		{
			Config:      r.resourcePluginsKeyVault(data, true, retentionChanged),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`(?s)cannot\s+change\s+from\s+7\s+to\s+30`),
		},
	})
}

func (r GenericResource) resourcePluginsKeyVault(data acceptance.TestData, enabled bool, properties string) string {
	return fmt.Sprintf(`
provider "azapi" {
  enable_resource_plugins = %[2]t
}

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
}
`, r.template(data), enabled, data.RandomString, properties)
}

func TestAccGenericResource_resourcePluginsRoleAssignment(t *testing.T) {
	data := acceptance.BuildTestData(t, "azapi_resource", "test")
	r := GenericResource{}

	const withCondition = `
      description      = "acceptance test"
      condition        = "@Resource[Microsoft.Storage/storageAccounts/blobServices/containers:name] StringEqualsIgnoreCase 'example'"
      conditionVersion = "2.0"
`
	data.ResourceTest(t, r, []resource.TestStep{
		{
			Config: r.resourcePluginsRoleAssignment(data, withCondition),
			Check: resource.ComposeTestCheckFunc(
				check.That(data.ResourceName).ExistsInAzure(r),
				check.That(data.ResourceName).Key("output.properties.description").HasValue("acceptance test"),
			),
		},
		{
			// The plugin sends null for the removed properties; an update that
			// omits them leaves them on the role assignment.
			Config: r.resourcePluginsRoleAssignment(data, ""),
			Check: resource.ComposeTestCheckFunc(
				check.That(data.ResourceName).ExistsInAzure(r),
				check.That(data.ResourceName).Key("output.properties.description").DoesNotExist(),
				check.That(data.ResourceName).Key("output.properties.condition").DoesNotExist(),
			),
		},
	})
}

func (r GenericResource) resourcePluginsRoleAssignment(data acceptance.TestData, properties string) string {
	return fmt.Sprintf(`
provider "azapi" {
  enable_resource_plugins = true
}

%[1]s

data "azapi_client_config" "current" {}

resource "azapi_resource" "test" {
  type      = "Microsoft.Authorization/roleAssignments@2022-04-01"
  parent_id = azapi_resource.resourceGroup.id
  name      = uuidv5("url", "acctest-role-assignment-%[2]s")
  body = {
    properties = {
      principalId      = data.azapi_client_config.current.object_id
      roleDefinitionId = "${data.azapi_client_config.current.subscription_resource_id}/providers/Microsoft.Authorization/roleDefinitions/2a2b9908-6ea1-4ae2-8e65-a410df84e7d1"
%[3]s
    }
  }
  response_export_values = ["properties.description", "properties.condition"]
}
`, r.template(data), data.RandomString, properties)
}
