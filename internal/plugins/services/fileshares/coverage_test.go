package fileshares_test

import (
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins/acceptance"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/fileshares"
)

func TestPluginCoverage(t *testing.T) {
	acceptance.RequireCoverage(t, fileshares.Plugins(), fileSharesSuite())
}
