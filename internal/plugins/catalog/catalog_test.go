package catalog_test

import (
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/azure"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/catalog"
)

// TestRulesResolveInEveryVersion is the resolve gate: every rule of every
// plugin must hold against the bicep definition of every embedded API version
// in the plugin's range, so a renamed property or a new enum value fails here
// instead of silently disabling or over-restricting a rule. A plugin with
// versioned rules is registered as one plugin per piece of its range, so each
// versioned set is checked only in the versions it applies to.
func TestRulesResolveInEveryVersion(t *testing.T) {
	covered := map[string]int{}
	for _, p := range catalog.Registry.Plugins() {
		covered[p.Type] += 0
		for _, version := range azure.GetApiVersions(p.Type) {
			if !p.Versions.Contains(version) {
				continue
			}
			def, err := azure.GetResourceDefinition(p.Type, version)
			if err != nil || def == nil {
				t.Errorf("%s@%s: loading definition: %v", p.Type, version, err)
				continue
			}
			covered[p.Type]++
			for _, err := range p.Resolve(def) {
				t.Errorf("%s@%s: %v", p.Type, version, err)
			}
		}
	}
	// A piece between two versioned ranges may hold no embedded version; the
	// type as a whole must hold at least one.
	for resourceType, n := range covered {
		if n == 0 {
			t.Errorf("the plugins for %s match no embedded API version", resourceType)
		}
	}
}
