package network

import (
	"slices"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// ExpressRouteCircuits returns the plugin for
// Microsoft.Network/expressRouteCircuits. Most rules for service-provider
// circuits were confirmed live at API version 2026-05-01; the ExpressRoute
// Direct rules, the drift equivalences and the authorization key warning were
// not, so the plugin is advisory.
func ExpressRouteCircuits() plugins.Plugin {
	return plugins.Plugin{
		Type:     "Microsoft.Network/expressRouteCircuits",
		Versions: plugins.From("2018-08-01"),
		Rules: plugins.Rules{
			// Azure assumes these when the configuration omits them.
			Defaults: map[string]any{"sku.tier": "Standard", "sku.family": "UnlimitedData"},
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
				[]plugins.Requirement{{
					Path:    "sku.family",
					When:    plugins.OneOf("sku.tier", "Basic", "Local"),
					Then:    plugins.Not(plugins.Equal("sku.family", "MeteredData")),
					Message: "cannot be `MeteredData` when `sku.tier` is `{sku.tier}`",
					On:      plugins.Create,
				}},
			),
			Transitions: map[string][]plugins.Transition{
				"properties.serviceProviderProperties.bandwidthInMbps": {plugins.NoDecrease(plugins.Replace,
					"cannot decrease from {from} to {to} in place, so the resource must be replaced")},
				"sku.family": {plugins.OneWay("UnlimitedData", "MeteredData", plugins.Replace,
					"cannot change from {from} to {to} in place, so the resource must be replaced")},
			},
			// Peerings and authorizations are child resources, usually managed
			// separately. Advisory: these never run until the plugin is verified.
			PreserveChildren: []plugins.RequestRule{
				{Path: "properties.peerings", Evidence: childEvidence},
				{Path: "properties.authorizations", Evidence: childEvidence},
			},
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
		}, {
			// MultiCloud circuits and their partner identity properties.
			Versions: plugins.From("2025-09-01"),
			Rules: plugins.Rules{
				Requirements: []plugins.Requirement{{
					Path: "properties.partnerAccountId",
					When: plugins.Equal("sku.tier", "MultiCloud"),
					Then: plugins.Or(plugins.Present("properties.partnerAccountId"),
						plugins.Present("properties.activationKey")),
					Message: "or `properties.activationKey` must be set when `sku.tier` is `MultiCloud`",
					On:      plugins.Create,
				}},
			},
		}},
	}
}

// childEvidence is not live evidence: a PUT that omits a child collection is
// documented to delete the children.
const childEvidence = "not confirmed live; ARM deletes child resources a PUT of the parent omits"
