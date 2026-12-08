// Package catalog lists the resource plugins built into the provider.
package catalog

import (
	"slices"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/authorization"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/keyvault"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/network"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/storage"
)

// Registry holds every built-in plugin, one Plugins() call per service.
var Registry = plugins.MustNewRegistry(slices.Concat(
	authorization.Plugins(),
	keyvault.Plugins(),
	network.Plugins(),
	storage.Plugins(),
)...)
