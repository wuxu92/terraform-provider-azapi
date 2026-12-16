package acceptance

import (
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

// TestExpectationCheck checks that a step's expectation holds only when each
// of its rules reports, with the severity of its summary.
func TestExpectationCheck(t *testing.T) {
	finding := func(id, message string) string { return "- " + message + " " + ruleMarker(id) }
	invalid := func(lines ...string) diagnostic {
		return diagnostic{severity: tfprotov6.DiagnosticSeverityError, summary: summaryInvalid, detail: strings.Join(lines, "\n")}
	}
	want := expectation{summary: summaryInvalid, rules: []string{"a", "b"}, fragment: "too short"}
	for _, tc := range []struct {
		name  string
		diags []diagnostic
		ok    bool
	}{
		{"every rule reports", []diagnostic{invalid(finding("a", "is too short"), finding("b", "is not set"))}, true},
		{"one rule reports", []diagnostic{invalid(finding("a", "is too short"))}, false},
		{"the other rule says it", []diagnostic{invalid(finding("a", "is not set"), finding("b", "is too short"))}, true},
		{"no rule says it", []diagnostic{invalid(finding("a", "is not set"), finding("b", "is not set"))}, false},
		{"as a warning", []diagnostic{{severity: tfprotov6.DiagnosticSeverityWarning, summary: summaryInvalid,
			detail: finding("a", "is too short") + "\n" + finding("b", "is not set")}}, false},
	} {
		if err := want.check(tc.diags); (err == nil) != tc.ok {
			t.Errorf("%s: got %v, want ok %t", tc.name, err, tc.ok)
		}
	}
}
