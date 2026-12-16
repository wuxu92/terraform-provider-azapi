package keyvault_test

import (
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins/acceptance"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/keyvault"
)

// accessPoliciesTemplate declares the vault the access policies belong to.
func accessPoliciesTemplate(d acceptance.Data) string {
	return `
resource "azapi_resource" "vault" {
  type      = "Microsoft.KeyVault/vaults@2025-05-01"
  parent_id = azapi_resource.resourceGroup.id
  name      = "acctestkv` + d.RandomString + `"
  location  = azapi_resource.resourceGroup.location
  body = {
    properties = {
      tenantId                  = data.azapi_client_config.current.tenant_id
      sku                       = { family = "A", name = "standard" }
      softDeleteRetentionInDays = 7
      accessPolicies            = []
    }
  }
}
`
}

func accessPoliciesSuite() acceptance.Suite {
	return acceptance.Suite{
		Plugin: keyvault.AccessPolicies(),
		Fixture: acceptance.Fixture{
			Name:     func(acceptance.Data) string { return "add" },
			Parent:   func(acceptance.Data) string { return "azapi_resource.vault.id" },
			Template: accessPoliciesTemplate,
			Extra:    "  timeouts {\n    create = \"3m\"\n  }",
		},
		Gating: M{"properties": M{"accessPolicies": []any{}}},
		Cases: []acceptance.Case{{
			Name:  "unsupported",
			Rules: []string{"unsupported"},
			Script: acceptance.FlagsOnCreate(
				M{"properties": M{"accessPolicies": []any{policy(M{"keys": []any{"Get"}})}}},
				"no GET or DELETE",
				acceptance.AzureRejects(`context deadline exceeded|timeout while waiting|NotFound|MethodNotAllowed|NoRegisteredProviderFound`),
			),
		}},
	}
}

func TestAccAccessPolicies(t *testing.T) {
	acceptance.Run(t, accessPoliciesSuite())
}
