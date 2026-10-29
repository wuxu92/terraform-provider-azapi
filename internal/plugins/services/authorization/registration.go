// Package authorization holds the resource plugins for Microsoft.Authorization
// types.
package authorization

import (
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// Plugins returns the resource plugins of this service, for the catalog.
func Plugins() []plugins.Plugin {
	return []plugins.Plugin{
		RoleAssignments(),
	}
}
