package keyvault_test

import (
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins/acceptance"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/keyvault"
)

func TestPluginCoverage(t *testing.T) {
	acceptance.RequireCoverage(t, keyvault.Plugins(), vaultsSuite(), accessPoliciesSuite())
}
