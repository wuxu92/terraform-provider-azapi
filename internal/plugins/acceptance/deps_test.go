package acceptance_test

import (
	"os/exec"
	"strings"
	"testing"
)

// TestNotInProvider keeps the framework out of the provider binary: only
// external test packages may import it.
func TestNotInProvider(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "github.com/Azure/terraform-provider-azapi").Output()
	if err != nil {
		t.Skipf("go list: %v", err)
	}
	const self = "github.com/Azure/terraform-provider-azapi/internal/plugins/acceptance"
	for _, pkg := range strings.Fields(string(out)) {
		if pkg == self {
			t.Fatalf("the provider imports %s; import it from external test packages only", self)
		}
	}
}
