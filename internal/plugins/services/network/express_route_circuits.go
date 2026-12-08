package network

import (
	"slices"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// ExpressRouteCircuits returns the plugin for
// Microsoft.Network/expressRouteCircuits. The rules are not confirmed live, so
// the plugin is advisory.
func ExpressRouteCircuits() plugins.Plugin {
	return plugins.Plugin{
		Type:     "Microsoft.Network/expressRouteCircuits",
		Versions: plugins.From("2018-08-01"),
		Rules: plugins.Rules{
			Validate: map[string][]plugins.Check{
				"sku.tier":                       {plugins.KnownValues()},
				"sku.family":                     {plugins.KnownValues()},
				"properties.expressRoutePort.id": {plugins.ResourceID("Microsoft.Network/expressRoutePorts")},
			},
			ForceNew: []string{
				"properties.serviceProviderProperties.serviceProviderName",
				"properties.serviceProviderProperties.peeringLocation",
				"properties.expressRoutePort.id",
			},
			Requirements: slices.Concat(
				[]plugins.Requirement{plugins.ConflictsWith("properties.serviceProviderProperties",
					"properties.expressRoutePort", "properties.bandwidthInGbps")},
				plugins.RequiredWhen(plugins.Present("properties.serviceProviderProperties"),
					"must be set when `properties.serviceProviderProperties` is set",
					"properties.serviceProviderProperties.serviceProviderName",
					"properties.serviceProviderProperties.peeringLocation",
					"properties.serviceProviderProperties.bandwidthInMbps"),
				plugins.RequiredWhen(plugins.Present("properties.expressRoutePort"),
					"must be set when `properties.expressRoutePort` is set",
					"properties.bandwidthInGbps"),
			),
			Transitions: map[string][]plugins.Transition{
				"properties.serviceProviderProperties.bandwidthInMbps": {plugins.NoDecrease(plugins.Replace,
					"cannot decrease from {from} to {to} in place, so the resource must be replaced")},
			},
			// Peerings and authorizations are child resources, usually managed
			// separately.
			KeepRemote: []string{"properties.peerings", "properties.authorizations"},
			Equivalent: map[string]plugins.Equivalence{
				"properties.serviceProviderProperties.serviceProviderName": plugins.IgnoreCase,
				"properties.serviceProviderProperties.peeringLocation":     plugins.IgnoreCase,
			},
		},
		Versioned: []plugins.VersionedRules{{
			Versions: plugins.From("2021-08-01"),
			Rules: plugins.Rules{
				Transitions: map[string][]plugins.Transition{
					"properties.authorizationKey": {{From: plugins.Creating, To: plugins.IsSet, Outcome: plugins.Warn,
						Message: "is not applied when the circuit is created; apply again after creation to set it"}},
				},
			},
		}},
	}
}
