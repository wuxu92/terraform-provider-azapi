// Package network holds the resource plugins for Microsoft.Network types.
package network

import (
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// Plugins returns the resource plugins of this service, for the catalog.
func Plugins() []plugins.Plugin {
	return []plugins.Plugin{
		ExpressRouteCircuits(),
	}
}
