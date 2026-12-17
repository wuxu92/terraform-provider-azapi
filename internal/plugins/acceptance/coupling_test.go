package acceptance

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// TestCoupling checks the strings of coupling.go against their sources.
func TestCoupling(t *testing.T) {
	src, err := os.ReadFile("../../services/azapi_resource_plugins.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{summaryInvalid, summaryWarning, summaryReplace, summaryAdjusted, summaryUnverified} {
		if !strings.Contains(string(src), `"`+s+`"`) {
			t.Errorf("azapi_resource_plugins.go no longer reports the summary %q", s)
		}
	}

	const typ = "Microsoft.Test/things"
	r, err := plugins.NewRegistry(plugins.Plugin{
		Type: typ, Versions: plugins.From("2020-01-01"), Enforce: true, VerifiedThrough: "2025-01-01",
		Rules: plugins.Rules{ForceNew: []string{"properties.k"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	errs := ruleOff("no-such-rule").policy(typ).Validate(r)
	if !slices.ContainsFunc(errs, func(err error) bool { return strings.Contains(err.Error(), policyError) }) {
		t.Errorf("no policy error for an unknown disabled rule contains %q: %v", policyError, errs)
	}
}

// TestRangeVerified checks which compiled plugins the gate requires cases
// for: a range is verified when it holds a version the plugin is verified
// with, including a preview From on VerifiedThrough's date.
func TestRangeVerified(t *testing.T) {
	for _, tc := range []struct {
		versions plugins.VersionRange
		through  string
		want     bool
	}{
		{plugins.VersionRange{From: "2023-01-01"}, "2025-06-01", true},
		{plugins.VersionRange{From: "2025-06-01"}, "2025-06-01", true},
		{plugins.VersionRange{From: "2025-06-01-preview"}, "2025-06-01", true},
		{plugins.VersionRange{From: "2025-06-01", Until: "2025-07-01"}, "2025-06-01-preview", true},
		{plugins.VersionRange{From: "2025-07-01"}, "2025-06-01", false},
		{plugins.VersionRange{From: "2025-06-02-preview"}, "2025-06-01", false},
	} {
		p := &plugins.Plugin{Type: "Microsoft.Test/things", Versions: tc.versions, Enforce: true, VerifiedThrough: tc.through}
		if got := rangeVerified(p); got != tc.want {
			t.Errorf("range %s verified through %s: got %t, want %t", tc.versions, tc.through, got, tc.want)
		}
	}
}
