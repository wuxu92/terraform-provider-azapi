package acceptance

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/Azure/terraform-provider-azapi/internal/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

// Summaries of the diagnostics azapi_resource reports for plugin findings.
const (
	summaryInvalid  = "Invalid configuration"
	summaryWarning  = "Configuration warning"
	summaryReplace  = "Resource replacement planned"
	summaryAdjusted = "Request adjusted by resource plugin"
	// summaryUnverified reports an Error finding of a plugin that is not
	// verified for the resource's API version, as a warning.
	summaryUnverified = "Configuration may be rejected by Azure"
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

// expectation is a diagnostic a step must, or must not, report.
type expectation struct {
	summary string
	// rules are the rules one of which the diagnostic must name; empty
	// matches a diagnostic of no rule, e.g. the warning that names effects
	// that do not run.
	rules []string
	// fragment must appear in the detail line of the finding.
	fragment string
	// absent requires that no diagnostic names any of rules.
	absent bool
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
	for _, d := range diags {
		if d.summary != e.summary {
			continue
		}
		for _, line := range strings.Split(d.detail, "\n") {
			if len(e.rules) == 0 && strings.Contains(line, e.fragment) {
				return nil
			}
			for _, id := range e.rules {
				if strings.Contains(line, ruleMarker(id)) && strings.Contains(line, e.fragment) {
					return nil
				}
			}
		}
	}
	return fmt.Errorf("no %q diagnostic of rules %v contains %q; diagnostics:\n%s", e.summary, e.rules, e.fragment, listDiagnostics(diags))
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

// planCheck runs fn against the plan.
type planCheck func(context.Context, plancheck.CheckPlanRequest) error

func (f planCheck) CheckPlan(ctx context.Context, req plancheck.CheckPlanRequest, resp *plancheck.CheckPlanResponse) {
	resp.Error = f(ctx, req)
}
