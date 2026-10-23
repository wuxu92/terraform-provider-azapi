// Package catalog lists the resource plugins built into the provider.
package catalog

import (
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/keyvault"
)

// Registry holds every built-in plugin.
var Registry = plugins.MustNewRegistry(
	keyvault.Vaults(),
)
