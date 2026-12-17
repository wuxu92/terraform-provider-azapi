package acceptance

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/Azure/terraform-provider-azapi/internal/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

type diagnostic struct {
	severity tfprotov6.DiagnosticSeverity
	summary  string
	detail   string
}

func (d diagnostic) String() string {
	return fmt.Sprintf("%s: %s", d.summary, d.detail)
}

// recorder keeps the diagnostics the provider returns for resource
// validation and planning, since Terraform's output wraps and decorates them.
type recorder struct {
	mu    sync.Mutex
	diags []diagnostic
}

func (r *recorder) record(diags []*tfprotov6.Diagnostic) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range diags {
		if d != nil {
			r.diags = append(r.diags, diagnostic{severity: d.Severity, summary: d.Summary, detail: d.Detail})
		}
	}
}

func (r *recorder) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.diags = nil
}

func (r *recorder) snapshot() []diagnostic {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]diagnostic(nil), r.diags...)
}

// ruleMarker is how a diagnostic detail names the rule of a finding.
func ruleMarker(id string) string {
	return fmt.Sprintf("(rule `%s`)", id)
}

// firedRules checks the finding lines of one severity, each ending in its
// rule marker, for rules: it returns the rules no line names, and whether a
// line naming one of them contains fragment.
func firedRules(rules, lines []string, fragment string) (silent []string, matched bool) {
	for _, id := range rules {
		fired := false
		for _, line := range lines {
			if strings.Contains(line, ruleMarker(id)) {
				fired = true
				matched = matched || strings.Contains(line, fragment)
			}
		}
		if !fired {
			silent = append(silent, id)
		}
	}
	return silent, matched
}

// expectation is a diagnostic a step must, or must not, report.
type expectation struct {
	summary string
	// rules are the rules that must each have a finding in a diagnostic of
	// summary; empty matches a diagnostic of no rule, e.g. the warning that
	// names effects that do not run.
	rules []string
	// fragment must appear in the detail line of the finding of one of
	// rules.
	fragment string
	// absent requires that no diagnostic names any of rules.
	absent bool
}

// severity is the severity azapi_resource reports a diagnostic of summary
// with.
func severity(summary string) tfprotov6.DiagnosticSeverity {
	if summary == summaryInvalid {
		return tfprotov6.DiagnosticSeverityError
	}
	return tfprotov6.DiagnosticSeverityWarning
}

func (e expectation) check(diags []diagnostic) error {
	if e.absent {
		for _, d := range diags {
			for _, id := range e.rules {
				if strings.Contains(d.detail, ruleMarker(id)) {
					return fmt.Errorf("rule %s still reports with the rule off: %s", id, d)
				}
			}
		}
		return nil
	}
	var lines []string
	for _, d := range diags {
		if d.summary == e.summary && d.severity == severity(e.summary) {
			lines = append(lines, strings.Split(d.detail, "\n")...)
		}
	}
	var problems []string
	silent, matched := firedRules(e.rules, lines, e.fragment)
	for _, id := range silent {
		problems = append(problems, fmt.Sprintf("rule %s has no finding in a %q diagnostic", id, e.summary))
	}
	if len(e.rules) == 0 {
		matched = slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, e.fragment) })
	}
	if !matched {
		problems = append(problems, fmt.Sprintf("no %q diagnostic of rules %v contains %q", e.summary, e.rules, e.fragment))
	}
	if len(problems) != 0 {
		return fmt.Errorf("%s; diagnostics:\n%s", strings.Join(problems, "; "), listDiagnostics(diags))
	}
	return nil
}

func listDiagnostics(diags []diagnostic) string {
	if len(diags) == 0 {
		return "  (none)"
	}
	var b strings.Builder
	for _, d := range diags {
		fmt.Fprintf(&b, "  - %s\n", strings.ReplaceAll(d.String(), "\n", "\n    "))
	}
	return b.String()
}

// recordingServer is the provider server, recording diagnostics.
type recordingServer struct {
	tfprotov6.ProviderServer
	rec *recorder
}

func (s recordingServer) ValidateResourceConfig(ctx context.Context, req *tfprotov6.ValidateResourceConfigRequest) (*tfprotov6.ValidateResourceConfigResponse, error) {
	resp, err := s.ProviderServer.ValidateResourceConfig(ctx, req)
	if resp != nil {
		s.rec.record(resp.Diagnostics)
	}
	return resp, err
}

func (s recordingServer) PlanResourceChange(ctx context.Context, req *tfprotov6.PlanResourceChangeRequest) (*tfprotov6.PlanResourceChangeResponse, error) {
	resp, err := s.ProviderServer.PlanResourceChange(ctx, req)
	if resp != nil {
		s.rec.record(resp.Diagnostics)
	}
	return resp, err
}

func (r *recorder) factories() map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"azapi": func() (tfprotov6.ProviderServer, error) {
			server, err := providerserver.NewProtocol6WithError(provider.AzureProvider())()
			if err != nil {
				return nil, err
			}
			return recordingServer{ProviderServer: server, rec: r}, nil
		},
	}
}
