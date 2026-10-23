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
