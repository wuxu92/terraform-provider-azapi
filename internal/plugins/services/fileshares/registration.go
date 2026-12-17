// Package fileshares holds the resource plugins for Microsoft.FileShares types.
package fileshares

import (
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// Plugins returns the resource plugins of this service, for the catalog.
func Plugins() []plugins.Plugin {
	return []plugins.Plugin{
		FileShares(),
	}
}
