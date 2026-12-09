package catalog_test

import (
	"os"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins/catalog"
)

// TestGuideRuleReference fails when the rule reference in the resource
// plugins guide is out of date; run go generate to update it.
func TestGuideRuleReference(t *testing.T) {
	doc, err := os.ReadFile("../../../docs/guides/feature_resource_plugins.md")
	if err != nil {
		t.Fatal(err)
	}
	want, err := catalog.SpliceRules(string(doc), catalog.RulesMarkdown(catalog.Registry))
	if err != nil {
		t.Fatal(err)
	}
	if string(doc) != want {
		t.Error("the rule reference in docs/guides/feature_resource_plugins.md is out of date; run go generate")
	}
}
