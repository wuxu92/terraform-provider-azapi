package fileshares_test

import (
	"reflect"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/azure"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/fileshares"
)

const (
	shareType    = "Microsoft.FileShares/fileShares"
	shareVersion = "2026-06-01"
	subnetID     = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Network/virtualNetworks/vnet/subnets/default"
)

func sharePlugin(t *testing.T) *plugins.Plugin {
	t.Helper()
	r, err := plugins.NewRegistry(fileshares.FileShares())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	p := r.Lookup(shareType, shareVersion)
	if p == nil {
		t.Fatal("plugin not found")
	}
	return p
}

// share returns an NFS share on SSD with the given provisioning; set edits its
// properties.
func share(storage, iops, throughput float64, set func(map[string]any)) map[string]any {
	properties := map[string]any{
		"mediaTier": "SSD", "redundancy": "Local", "protocol": "NFS",
		"provisionedStorageGiB": storage, "provisionedIOPerSec": iops, "provisionedThroughputMiBPerSec": throughput,
	}
	if set != nil {
		set(properties)
	}
	return map[string]any{"name": "share1", "location": "eastus2", "properties": properties}
}

func TestFileSharesValidate(t *testing.T) {
	p := sharePlugin(t)
	def, err := azure.GetResourceDefinition(shareType, shareVersion)
	if err != nil || def == nil {
		t.Fatalf("loading definition: %v", err)
	}
	withSubnet := func(id string) func(map[string]any) {
		return func(properties map[string]any) {
			properties["publicAccessProperties"] = map[string]any{"allowedSubnets": []any{id}}
		}
	}
	cases := []struct {
		name     string
		doc      map[string]any
		wantPath string
	}{
		{"valid", share(32, 3000, 100, withSubnet(subnetID)), ""},
		{"storage below 32 GiB", share(31, 3000, 100, nil), "properties.provisionedStorageGiB"},
		{"allowed subnet of another type", share(32, 3000, 100, withSubnet("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Network/virtualNetworks/vnet")),
			"properties.publicAccessProperties.allowedSubnets[0]"},
	}
	for _, c := range cases {
		got := p.Validate(c.doc, def)
		if paths := findingPaths(got); !reflect.DeepEqual(paths, nonEmpty(c.wantPath)) {
			t.Errorf("%s: findings %v, want one at %q", c.name, got, c.wantPath)
		}
	}
}

func TestFileSharesPlanDiff(t *testing.T) {
	p := sharePlugin(t)
	existing := share(64, 6000, 200, nil)
	without := func(path string) func(map[string]any) {
		return func(properties map[string]any) { delete(properties, path) }
	}
	cases := []struct {
		name           string
		prior, planned map[string]any
		wantFinding    string
		wantSeverity   plugins.Severity
		// alsoFindings are further findings expected after wantFinding.
		alsoFindings []string
	}{
		{name: "create", planned: existing},
		{name: "no change", prior: existing, planned: share(64, 6000, 200, nil)},
		{name: "storage decrease", prior: existing, planned: share(32, 6000, 200, nil),
			wantFinding: "properties.provisionedStorageGiB", wantSeverity: plugins.Warning},
		{name: "storage increase", prior: existing, planned: share(128, 6000, 200, nil)},
		{name: "iops decrease", prior: existing, planned: share(64, 3000, 200, nil),
			wantFinding: "properties.provisionedIOPerSec", wantSeverity: plugins.Warning},
		{name: "throughput decrease", prior: existing, planned: share(64, 6000, 100, nil),
			wantFinding: "properties.provisionedThroughputMiBPerSec", wantSeverity: plugins.Warning},
		{name: "storage removed", prior: existing, planned: share(64, 6000, 200, without("provisionedStorageGiB")),
			wantFinding: "properties.provisionedStorageGiB"},
		{name: "protocol removed", prior: existing, planned: share(64, 6000, 200, without("protocol")),
			wantFinding: "properties.protocol"},
		{name: "properties removed", prior: existing, planned: map[string]any{"name": "share1", "location": "eastus2"},
			wantFinding: "properties", alsoFindings: []string{"properties.protocol", "properties.provisionedStorageGiB"}},
		{name: "iops at most 102400 needs more than 32 GiB", prior: share(32, 3000, 100, nil), planned: share(32, 102400, 100, nil),
			wantFinding: "properties.provisionedStorageGiB"},
		{name: "high iops with larger storage", prior: share(32, 3000, 100, nil), planned: share(17480, 102400, 100, nil)},
		{name: "high iops on create", planned: share(32, 102400, 100, nil)},
		{name: "throughput at least 10340 needs more than 32 GiB", prior: share(32, 3000, 100, nil), planned: share(32, 3000, 10340, nil),
			wantFinding: "properties.provisionedStorageGiB"},
		{name: "high throughput on create", planned: share(32, 3000, 10340, nil)},
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Prior: c.prior, Planned: c.planned})
		if len(got.Replace) != 0 {
			t.Errorf("%s: unexpected replace %v", c.name, got.Replace)
		}
		want := append(nonEmpty(c.wantFinding), c.alsoFindings...)
		if paths := findingPaths(got.Findings); !reflect.DeepEqual(paths, want) {
			t.Errorf("%s: findings %v, want %v", c.name, got.Findings, want)
		} else if len(got.Findings) > 0 && got.Findings[0].Severity != c.wantSeverity {
			t.Errorf("%s: severity %v, want %v", c.name, got.Findings[0].Severity, c.wantSeverity)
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
