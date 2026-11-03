package keyvault

import (
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// AccessPolicies returns the plugin for Microsoft.KeyVault/vaults/accessPolicies.
//
// The resource name is an operation, add, replace or remove, and the API has
// only a PUT for it: the bicep definition of every API version declares no
// readable scope, the REST spec has no GET or DELETE, and a GET of
// vaults/{name}/accessPolicies/add returned 404 against the live API
// (2023-07-01). azapi_resource reads the resource after the PUT and retries a
// 404 until the create timeout, so the type is rejected at plan time.
func AccessPolicies() plugins.Plugin {
	return plugins.Plugin{
		Type:     "Microsoft.KeyVault/vaults/accessPolicies",
		Versions: plugins.From("2016-10-01"),
		Enforce:  true,
		Rules: plugins.Rules{
			Unsupported: "is not supported by azapi_resource: the API has no GET or DELETE for access policies, " +
				"so azapi_resource would retry reading them after the PUT until the create timeout. " +
				"Set the access policies in `properties.accessPolicies` of the Microsoft.KeyVault/vaults resource instead",
		},
	}
}
