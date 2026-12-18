package keyvault

import (
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// AccessPolicies returns the plugin for Microsoft.KeyVault/vaults/accessPolicies.
// The API has no GET for this type, so azapi_resource cannot manage it.
func AccessPolicies() plugins.Plugin {
	return plugins.Plugin{
		Type:     "Microsoft.KeyVault/vaults/accessPolicies",
		Versions: plugins.From("2016-10-01"),
		Previews: true,
		Enforce:  true,
		// The API definitions through this version declare no GET.
		VerifiedVersions: []string{"2026-05-15"},
		Rules: plugins.Rules{
			Unsupported: "is not supported by azapi_resource: the API has no GET or DELETE for access policies, " +
				"so azapi_resource would retry reading them after the PUT until the create timeout. " +
				"Set the access policies in `properties.accessPolicies` of the Microsoft.KeyVault/vaults resource instead",
		},
	}
}
