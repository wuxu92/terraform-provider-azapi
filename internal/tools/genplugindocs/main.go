// Command genplugindocs renders the rule reference of the built-in resource
// plugins into the resource plugins guide, between catalog.BeginMarker and
// catalog.EndMarker. Run it from the repository root (go generate does).
package main

import (
	"log"
	"os"

	"github.com/Azure/terraform-provider-azapi/internal/plugins/catalog"
)

const guide = "docs/guides/feature_resource_plugins.md"

func main() {
	doc, err := os.ReadFile(guide)
	if err != nil {
		log.Fatal(err)
	}
	out, err := catalog.SpliceRules(string(doc), catalog.RulesMarkdown(catalog.Registry))
	if err != nil {
		log.Fatalf("%s: %v", guide, err)
	}
	if err := os.WriteFile(guide, []byte(out), 0o644); err != nil {
		log.Fatal(err)
	}
}
