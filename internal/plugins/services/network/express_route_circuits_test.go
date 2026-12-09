package network_test

import (
	"reflect"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/azure"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/network"
)

const circuitType = "Microsoft.Network/expressRouteCircuits"

func circuitPlugin(t *testing.T, version string) *plugins.Plugin {
	t.Helper()
	r, err := plugins.NewRegistry(network.ExpressRouteCircuits())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	p := r.Lookup(circuitType, version)
	if p == nil {
		t.Fatal("plugin not found")
	}
	return p
}

func circuit(properties map[string]any) map[string]any {
	return map[string]any{
		"name": "er-demo", "location": "westus",
		"sku":        map[string]any{"name": "Standard_MeteredData", "tier": "Standard", "family": "MeteredData"},
		"properties": properties,
	}
}

func provider(name, location string, mbps float64) map[string]any {
	return map[string]any{"serviceProviderProperties": map[string]any{
		"serviceProviderName": name, "peeringLocation": location, "bandwidthInMbps": mbps,
	}}
}

// withSku sets the SKU of doc; an empty family is omitted.
func withSku(doc map[string]any, tier, family string) map[string]any {
	sku := map[string]any{"name": tier + "_" + family, "tier": tier}
	if family != "" {
		sku["family"] = family
	}
	doc["sku"] = sku
	return doc
}

const portID = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Network/expressRoutePorts/port"

func TestExpressRouteCircuitValidate(t *testing.T) {
	p := circuitPlugin(t, "2025-07-01")
	def, err := azure.GetResourceDefinition(circuitType, "2025-07-01")
	if err != nil || def == nil {
		t.Fatalf("loading definition: %v", err)
	}
	if f := p.Validate(circuit(provider("Equinix", "Silicon Valley", 50)), def); len(f) != 0 {
		t.Fatalf("valid: unexpected findings %v", f)
	}
	unknownTier := circuit(provider("Equinix", "Silicon Valley", 50))
	unknownTier["sku"].(map[string]any)["tier"] = "Gold"
	cases := []struct {
		name     string
		doc      map[string]any
		wantPath string
	}{
		{"unknown sku tier", unknownTier, "sku.tier"},
		{"port id of another type", circuit(map[string]any{
			"expressRoutePort": map[string]any{"id": portID + "/links/link1"}, "bandwidthInGbps": 10.0,
		}), "properties.expressRoutePort.id"},
	}
	for _, c := range cases {
		got := p.Validate(c.doc, def)
		if len(got) != 1 || got[0].Path != c.wantPath {
			t.Errorf("%s: findings %v, want one at %s", c.name, got, c.wantPath)
		}
	}
}

func TestExpressRouteCircuitPlanDiff(t *testing.T) {
	p := circuitPlugin(t, "2025-07-01")
	existing := circuit(provider("Equinix", "Silicon Valley", 100))
	withAuthorizationKey := circuit(provider("Equinix", "Silicon Valley", 100))
	withAuthorizationKey["properties"].(map[string]any)["authorizationKey"] = "key"
	cases := []struct {
		name           string
		prior, planned map[string]any
		wantReplace    string
		wantFinding    string
		wantSeverity   plugins.Severity
	}{
		{name: "create", planned: existing},
		{name: "provider changes", prior: existing, planned: circuit(provider("Megaport", "Silicon Valley", 100)),
			wantReplace: "properties.serviceProviderProperties.serviceProviderName"},
		{name: "provider re-cased", prior: existing, planned: circuit(provider("equinix", "silicon valley", 100))},
		{name: "bandwidth decreases", prior: existing, planned: circuit(provider("Equinix", "Silicon Valley", 50)),
			wantReplace: "properties.serviceProviderProperties.bandwidthInMbps"},
		{name: "bandwidth increases", prior: existing, planned: circuit(provider("Equinix", "Silicon Valley", 200))},
		{name: "provider and port", planned: circuit(map[string]any{
			"serviceProviderProperties": provider("Equinix", "Silicon Valley", 100)["serviceProviderProperties"],
			"expressRoutePort":          map[string]any{"id": portID},
			"bandwidthInGbps":           10.0,
		}), wantFinding: "properties.serviceProviderProperties"},
		{name: "provider without bandwidth", planned: circuit(map[string]any{
			"serviceProviderProperties": map[string]any{"serviceProviderName": "Equinix", "peeringLocation": "Silicon Valley"},
		}), wantFinding: "properties.serviceProviderProperties.bandwidthInMbps"},
		{name: "port without bandwidth", planned: circuit(map[string]any{"expressRoutePort": map[string]any{"id": portID}}),
			wantFinding: "properties.bandwidthInGbps"},
		{name: "authorization key on create", planned: withAuthorizationKey,
			wantFinding: "properties.authorizationKey", wantSeverity: plugins.Warning},
		{name: "authorization key on update", prior: existing, planned: withAuthorizationKey},
		{name: "family downgrades", prior: withSku(circuit(provider("Equinix", "Silicon Valley", 100)), "Standard", "UnlimitedData"),
			planned: existing, wantReplace: "sku.family"},
		{name: "family upgrades", prior: existing,
			planned: withSku(circuit(provider("Equinix", "Silicon Valley", 100)), "Standard", "UnlimitedData")},
		{name: "basic with metered data", planned: withSku(circuit(provider("Equinix", "Silicon Valley", 50)), "Basic", "MeteredData"),
			wantFinding: "sku.family"},
		{name: "local with unlimited data", planned: withSku(circuit(provider("Equinix", "Silicon Valley", 1000)), "Local", "UnlimitedData")},
		{name: "basic without family", planned: withSku(circuit(provider("Equinix", "Silicon Valley", 50)), "Basic", "")},
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Prior: c.prior, Planned: c.planned})
		if paths := findingPaths(got.Replace); !reflect.DeepEqual(paths, nonEmpty(c.wantReplace)) {
			t.Errorf("%s: replace %v, want %v", c.name, paths, nonEmpty(c.wantReplace))
		}
		if paths := findingPaths(got.Findings); !reflect.DeepEqual(paths, nonEmpty(c.wantFinding)) {
			t.Errorf("%s: findings %v, want %v", c.name, got.Findings, nonEmpty(c.wantFinding))
		} else if len(got.Findings) == 1 && got.Findings[0].Severity != c.wantSeverity {
			t.Errorf("%s: severity %v, want %v", c.name, got.Findings[0].Severity, c.wantSeverity)
		}
	}
}

func TestExpressRouteCircuitMultiCloud(t *testing.T) {
	multiCloud := func(properties map[string]any) map[string]any {
		properties["serviceProviderProperties"] = provider("AWS", "useast", 1000)["serviceProviderProperties"]
		return withSku(circuit(properties), "MultiCloud", "MeteredData")
	}
	cases := []struct {
		name        string
		version     string
		planned     map[string]any
		wantFinding string
	}{
		{"no partner identity", "2025-09-01", multiCloud(map[string]any{}), "properties.partnerAccountId"},
		{"partner account", "2025-09-01", multiCloud(map[string]any{"partnerAccountId": "123456789012"}), ""},
		{"activation key", "2025-09-01", multiCloud(map[string]any{"activationKey": "key"}), ""},
		{"standard without partner identity", "2025-09-01", circuit(provider("Equinix", "Silicon Valley", 50)), ""},
		{"before partner identity existed", "2025-07-01", multiCloud(map[string]any{}), ""},
	}
	for _, c := range cases {
		got := circuitPlugin(t, c.version).PlanDiff(plugins.Diff{Planned: c.planned})
		if paths := findingPaths(got.Findings); !reflect.DeepEqual(paths, nonEmpty(c.wantFinding)) {
			t.Errorf("%s: findings %v, want %v", c.name, got.Findings, nonEmpty(c.wantFinding))
		}
	}
}

func TestExpressRouteCircuitPreparePut(t *testing.T) {
	p := circuitPlugin(t, "2025-07-01")
	peerings := []any{map[string]any{"name": "AzurePrivatePeering"}}
	authorizations := []any{map[string]any{"name": "auth1"}}
	remote := map[string]any{"properties": map[string]any{"peerings": peerings, "authorizations": authorizations}}
	cases := []struct {
		name         string
		body, remote map[string]any
		want         map[string]any
	}{
		{"create", map[string]any{"properties": map[string]any{}}, nil, map[string]any{"properties": map[string]any{}}},
		{"update keeps child resources", map[string]any{"properties": map[string]any{}}, remote,
			map[string]any{"properties": map[string]any{"peerings": peerings, "authorizations": authorizations}}},
		{"configured peerings win", map[string]any{"properties": map[string]any{"peerings": []any{}}}, remote,
			map[string]any{"properties": map[string]any{"peerings": []any{}, "authorizations": authorizations}}},
	}
	for _, c := range cases {
		p.PreparePut(&plugins.Put{Body: c.body, Update: c.remote != nil, Remote: c.remote}, nil)
		if !reflect.DeepEqual(c.body, c.want) {
			t.Errorf("%s: body = %v, want %v", c.name, c.body, c.want)
		}
	}
}

func findingPaths(findings []plugins.Finding) []string {
	var out []string
	for _, f := range findings {
		out = append(out, f.Path)
	}
	return out
}

func nonEmpty(path string) []string {
	if path == "" {
		return nil
	}
	return []string{path}
}
