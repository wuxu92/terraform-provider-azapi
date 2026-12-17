// Package catalog lists the resource plugins built into the provider.
package catalog

import (
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/authorization"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/fileshares"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/keyvault"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/network"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/storage"
)

// Service is one package under internal/plugins/services and the plugins its
// Plugins() declares.
type Service struct {
	// Name is the package's directory name.
	Name    string
	Plugins []plugins.Plugin
}

// Services lists every service package. Adding a service is one entry here.
var Services = []Service{
	{Name: "authorization", Plugins: authorization.Plugins()},
	{Name: "fileshares", Plugins: fileshares.Plugins()},
	{Name: "keyvault", Plugins: keyvault.Plugins()},
	{Name: "network", Plugins: network.Plugins()},
	{Name: "storage", Plugins: storage.Plugins()},
}

// Registry holds every built-in plugin, those of every service.
var Registry = plugins.MustNewRegistry(declarations()...)

func declarations() []plugins.Plugin {
	var out []plugins.Plugin
	for _, s := range Services {
		out = append(out, s.Plugins...)
	}
	return out
}
