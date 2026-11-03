// Package keyvault holds the resource plugins for Microsoft.KeyVault types.
package keyvault

import (
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// Plugins returns the resource plugins of this service, for the catalog.
func Plugins() []plugins.Plugin {
	return []plugins.Plugin{
		Vaults(),
		AccessPolicies(),
	}
}
