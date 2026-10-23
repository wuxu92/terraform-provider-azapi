package catalog_test

import (
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/azure"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/catalog"
)

// TestRulesResolveInEveryVersion is the resolve gate: every rule of every
// plugin must hold against the bicep definition of every embedded API version
// in the plugin's range, so a renamed property or a new enum value fails here
// instead of silently disabling or over-restricting a rule.
func TestRulesResolveInEveryVersion(t *testing.T) {
	for _, p := range catalog.Registry.Plugins() {
		covered := 0
		for _, version := range azure.GetApiVersions(p.Type) {
			if !p.Versions.Contains(version) {
				continue
			}
			def, err := azure.GetResourceDefinition(p.Type, version)
			if err != nil || def == nil {
				t.Errorf("%s@%s: loading definition: %v", p.Type, version, err)
				continue
			}
			covered++
			for _, err := range p.Resolve(def) {
				t.Errorf("%s@%s: %v", p.Type, version, err)
			}
		}
		if covered == 0 {
			t.Errorf("%s %s matches no embedded API version", p.Type, p.Versions)
		}
	}
}
