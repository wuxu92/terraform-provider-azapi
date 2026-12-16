package storage_test

import (
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins/acceptance"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/storage"
)

func TestPluginCoverage(t *testing.T) {
	acceptance.RequireCoverage(t, storage.Plugins(), storageAccountsSuite())
}
