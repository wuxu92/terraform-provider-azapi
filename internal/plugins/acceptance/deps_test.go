package acceptance_test

import (
	"os/exec"
	"strings"
	"testing"
)

// TestNotInProvider keeps the framework out of the provider binary: only
// external test packages may import it. The plugins the provider loads,
// through the catalog, must not depend on terraform-plugin-testing either.
// The provider binary as a whole already does, through internal/services, so
// the check is on the catalog.
func TestNotInProvider(t *testing.T) {
	// go test runs with the go command, but a test binary built with -c may
	// run where it is missing; any other go list failure is a broken module.
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("the go command is not on PATH")
	}
	const self = "github.com/Azure/terraform-provider-azapi/internal/plugins/acceptance"
	for pkg, banned := range map[string][]string{
		"github.com/Azure/terraform-provider-azapi":                          {self},
		"github.com/Azure/terraform-provider-azapi/internal/plugins/catalog": {self, "github.com/hashicorp/terraform-plugin-testing"},
	} {
		out, err := exec.Command("go", "list", "-deps", pkg).Output()
		if err != nil {
			t.Fatalf("go list -deps %s: %v", pkg, err)
		}
		for _, dep := range strings.Fields(string(out)) {
			for _, b := range banned {
				if dep == b || strings.HasPrefix(dep, b+"/") {
					t.Errorf("%s depends on %s; import it from external test packages only", pkg, dep)
				}
			}
		}
	}
}
