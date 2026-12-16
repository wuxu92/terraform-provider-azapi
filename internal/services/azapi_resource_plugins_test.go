package services_test

import (
	"fmt"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/acceptance"
	"github.com/Azure/terraform-provider-azapi/internal/acceptance/check"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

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
