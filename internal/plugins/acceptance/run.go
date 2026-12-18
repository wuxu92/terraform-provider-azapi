package acceptance

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	acc "github.com/Azure/terraform-provider-azapi/internal/acceptance"
	"github.com/Azure/terraform-provider-azapi/internal/azure/location"
	"github.com/Azure/terraform-provider-azapi/internal/clients"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/utils"
	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Environment variables that gate the live cases, on top of TF_ACC.
const (
	// EnvPluginAcc set to 1 runs the live plugin cases.
	EnvPluginAcc = "ARM_PLUGIN_ACC"
	// EnvExpensive set to 1 also runs the cases marked Expensive.
	EnvExpensive = "ARM_PLUGIN_ACC_EXPENSIVE"
)

// gatingRule is a rule ID no plugin declares.
const gatingRule = "acceptance:no-such-rule"

// Run runs the live cases of s against Azure, in parallel subtests grouped
// by tier: "gating" (the generated cases that check how the provider policy,
// resource_plugin, the API version and ignore_body_changes gate the plugin),
// "plan" (cases that create nothing), "lifecycle" and "expensive". Offline
// cases run in RequireCoverage only.
//
// Run skips unless TF_ACC is set, to any non-empty value as
// terraform-plugin-testing requires, and ARM_PLUGIN_ACC is exactly 1; it needs
// ARM_TEST_LOCATION and Azure credentials the provider and the
// DefaultAzureCredential chain accept, e.g. an Azure CLI login.
func Run(t *testing.T, s Suite) {
	t.Helper()
	if os.Getenv(resource.EnvTfAcc) == "" || os.Getenv(EnvPluginAcc) != "1" {
		t.Skipf("set %s and %s=1 to run the plugin acceptance cases", resource.EnvTfAcc, EnvPluginAcc)
	}
	if os.Getenv("ARM_TEST_LOCATION") == "" {
		t.Fatal("ARM_TEST_LOCATION must be set")
	}
	s, err := s.resolve()
	if err != nil {
		t.Fatal(err)
	}
	client, err := acc.BuildTestClient()
	if err != nil {
		t.Fatalf("building the Azure client: %v", err)
	}
	tiers := map[tier][]liveCase{tierGating: s.gatingCases()}
	for i := range tiers[tierGating] {
		tiers[tierGating][i].version = s.version()
	}
	// Each case runs against every verified version, the generated cases
	// against the latest only.
	versions := s.versions()
	for _, c := range s.Cases {
		if tr := c.tier(); tr != tierOffline {
			for _, v := range versions {
				name := c.Name
				if len(versions) > 1 {
					name += "@" + v
				}
				tiers[tr] = append(tiers[tr], liveCase{name: name, c: c, version: v, steps: c.Script.spec().live})
			}
		}
	}
	for _, tr := range liveTiers {
		cases := tiers[tr]
		if len(cases) == 0 {
			continue
		}
		t.Run(string(tr), func(t *testing.T) {
			if tr == tierExpensive && os.Getenv(EnvExpensive) != "1" {
				t.Skipf("set %s=1 to run the expensive cases", EnvExpensive)
			}
			t.Parallel()
			for _, lc := range cases {
				t.Run(lc.name, func(t *testing.T) {
					t.Parallel()
					r := &runner{suite: s, c: lc.c, data: liveData(), version: lc.version, client: client, rec: &recorder{}}
					r.run(t, lc.steps(r))
				})
			}
		})
	}
}

// liveCase is a subtest of Run: a case of the suite, or a generated one.
type liveCase struct {
	name    string
	c       Case
	version string
	steps   func(*runner) []step
}

func liveData() Data {
	return Data{TestData: acc.TestData{
		RandomInteger:     acc.RandTimeInt(),
		RandomString:      acctest.RandStringFromCharSet(5, acctest.CharSetAlphaNum),
		LocationPrimary:   location.Normalize(os.Getenv("ARM_TEST_LOCATION")),
		LocationSecondary: location.Normalize(os.Getenv("ARM_TEST_LOCATION_ALT")),
		LocationTernary:   location.Normalize(os.Getenv("ARM_TEST_LOCATION_ALT2")),
		ResourceName:      resourceAddress,
		ResourceType:      "azapi_resource",
	}}
}

// step is one Terraform step of a case.
type step struct {
	label string
	// version overrides the case's API version.
	version string
	toggle  toggle
	// body nil leaves the resource out of the configuration.
	body   M
	suffix string
	plan   bool
	// nonEmpty expects the plan after the step to change the resource.
	nonEmpty bool
	// after is the action of the plan after an apply step and refresh.
	after plancheck.ResourceActionType
	err   *regexp.Regexp
	// action is the planned action of the resource: before the apply, or
	// for a plan step in its plan.
	action plancheck.ResourceActionType
	// checks hold for the resource as Azure returns it after the apply.
	checks []RemoteCheck
	// outputs are the checks of an earlier step whose outputs the
	// configuration keeps, so that a plan does not change for removing them.
	outputs []RemoteCheck
	// expect holds for the diagnostics of the step.
	expect []expectation
}

type runner struct {
	suite   Suite
	c       Case
	data    Data
	version string
	client  *clients.Client
	rec     *recorder
}

func (r *runner) run(t *testing.T, steps []step) {
	tcSteps := make([]resource.TestStep, len(steps))
	for i, st := range steps {
		var prev *step
		if i > 0 {
			prev = &steps[i-1]
			if len(st.checks) == 0 {
				st.outputs = append(append([]RemoteCheck{}, prev.checks...), prev.outputs...)
				steps[i].outputs = st.outputs
			}
		}
		tcSteps[i] = r.testStep(t, i, prev, st)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: r.rec.factories(),
		Steps:                    tcSteps,
		CheckDestroy:             r.checkGone,
	})
	// Each step's PreConfig verifies the step before it; the last step is
	// verified here. Destroying records no plugin diagnostics: the
	// configuration is the last step's, and the plan of a destroy has none.
	if err := r.verify(len(steps)-1, steps[len(steps)-1]); err != nil {
		t.Error(err)
	}
}

func (r *runner) testStep(t *testing.T, i int, prev *step, st step) resource.TestStep {
	ts := resource.TestStep{
		Config: r.config(st),
		PreConfig: func() {
			if prev != nil {
				if err := r.verify(i-1, *prev); err != nil {
					t.Error(err)
				}
			}
			r.rec.reset()
		},
		PlanOnly:           st.plan,
		ExpectNonEmptyPlan: st.nonEmpty,
		ExpectError:        st.err,
	}
	if st.action != "" {
		check := plancheck.ExpectResourceAction(resourceAddress, st.action)
		if st.plan {
			// The refreshed plan, so that a replacement the refresh causes
			// shows.
			ts.ConfigPlanChecks.PostApplyPostRefresh = []plancheck.PlanCheck{check}
		} else {
			ts.ConfigPlanChecks.PreApply = []plancheck.PlanCheck{check}
		}
	}
	if st.after != "" {
		ts.ConfigPlanChecks.PostApplyPostRefresh = []plancheck.PlanCheck{plancheck.ExpectResourceAction(resourceAddress, st.after)}
	}
	if len(st.checks) != 0 {
		ts.Check = func(state *terraform.State) error {
			remote, err := r.get(state)
			if err != nil {
				return err
			}
			values := map[string]any{}
			for name, o := range state.RootModule().Outputs {
				values[name] = o.Value
			}
			checks, err := resolved(st.checks, values)
			if err != nil {
				return err
			}
			if err := checkRemote(remote, checks); err != nil {
				return fmt.Errorf("%s: %w", st.label, err)
			}
			return nil
		}
	}
	return ts
}

// config renders the configuration of st.
func (r *runner) config(st step) string {
	return r.suite.config(r.data, configuration{
		version: cmp.Or(st.version, r.version),
		toggle:  st.toggle,
		body:    st.body,
		name:    r.suite.resourceName(r.data, r.c) + st.suffix,
		more:    r.c.extra(r.data, append(slices.Clone(st.checks), st.outputs...)),
	})
}

func (r *runner) verify(i int, st step) error {
	diags := r.rec.snapshot()
	var problems []string
	for _, e := range st.expect {
		if err := e.check(diags); err != nil {
			problems = append(problems, err.Error())
		}
	}
	if len(problems) != 0 {
		return fmt.Errorf("step %d (%s): %s", i+1, st.label, strings.Join(problems, "\n"))
	}
	return nil
}

func (r *runner) resourceID(state *terraform.State) (string, bool) {
	if state == nil || state.RootModule() == nil {
		return "", false
	}
	rs, ok := state.RootModule().Resources[resourceAddress]
	if !ok || rs.Primary == nil || rs.Primary.ID == "" {
		return "", false
	}
	return rs.Primary.ID, true
}

func (r *runner) get(state *terraform.State) (any, error) {
	id, ok := r.resourceID(state)
	if !ok {
		return nil, fmt.Errorf("%s is not in the state", resourceAddress)
	}
	remote, err := r.client.ResourceClient.Get(context.Background(), id, r.version, clients.DefaultRequestOptions())
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", id, err)
	}
	return remote, nil
}

func (r *runner) checkGone(state *terraform.State) error {
	id, ok := r.resourceID(state)
	if !ok {
		return nil
	}
	_, err := r.client.ResourceClient.Get(context.Background(), id, r.version, clients.DefaultRequestOptions())
	switch {
	case err == nil:
		return fmt.Errorf("%s still exists", id)
	case utils.ResponseErrorWasNotFound(err):
		return nil
	}
	return fmt.Errorf("reading %s: %w", id, err)
}

// errorPattern matches the Terraform output of a diagnostic with summary
// naming one of rules, across the lines Terraform wraps.
func errorPattern(summary string, rules []string) *regexp.Regexp {
	quoted := make([]string, len(rules))
	for i, id := range rules {
		quoted[i] = regexp.QuoteMeta(id)
	}
	return regexp.MustCompile(regexp.QuoteMeta(summary) + `[\s\S]*\(rule[\s│]+` + "`(?:" + strings.Join(quoted, "|") + ")`" + `\)`)
}

// The step builders below use this notation: on runs every rule, off
// disables the case's rules, and unguarded also disables schema validation,
// so the request reaches Azure as the configuration has it.

func (r *runner) off() toggle       { return ruleOff(r.c.Rules...) }
func (r *runner) unguarded() toggle { return unchecked(r.c.Rules...) }

// absent expects that no diagnostic names the case's rules.
func (r *runner) absent() []expectation {
	return []expectation{{rules: r.c.Rules, absent: true}}
}

func (r *runner) create(t toggle, body M) step {
	return step{label: "create with " + t.String(), toggle: t, body: body}
}

// setup creates from with every rule on and, for a Through script, updates
// it to the Through body.
func (r *runner) setup() []step {
	s := r.c.Script
	steps := []step{r.create(on(), s.from)}
	if s.through != nil {
		steps = append(steps, step{label: "update to the Through body with " + on().String(), toggle: on(), body: s.through,
			action: plancheck.ResourceActionUpdate, checks: s.throughChecks, expect: r.absent()})
	}
	return steps
}

// evidence sends body with t, which disables the case's rules: the step
// shows what Azure does with the request. It returns nil for NoEvidence, and
// whether Azure applies the request.
func (r *runner) evidence(t toggle, body M) (st *step, applied bool) {
	ev := r.c.Script.evidence
	if ev.kind == evidenceNone {
		return nil, false
	}
	st = &step{label: "evidence with " + t.String() + ": " + ev.String(), toggle: t, body: body, expect: r.absent()}
	switch ev.kind {
	case evidenceRejects:
		st.err = regexp.MustCompile(ev.pattern)
	case evidenceIgnores:
		st.nonEmpty = true
		st.checks = ev.checks
	case evidenceAccepts:
		st.checks = ev.checks
	}
	return st, ev.kind != evidenceRejects
}

// diagnosticSteps plan the body, or create from and plan the change: the
// rules report the finding with every rule on and nothing with them off,
// and Azure answers the request with the evidence.
func (r *runner) diagnosticSteps() []step {
	s, k := r.c.Script, r.c.Script.spec()
	var steps []step
	label := "plan"
	if k.change {
		steps = append(steps, r.setup()...)
		label = "plan the change"
	}
	finding := step{label: label + " with " + on().String(), toggle: on(), body: s.to, plan: true, nonEmpty: true}
	summary := summaryWarning
	if k.severity == plugins.Error {
		summary = summaryInvalid
		finding.err = errorPattern(summaryInvalid, r.c.Rules)
	}
	finding.expect = []expectation{{summary: summary, rules: r.c.Rules, fragment: s.expect}}
	steps = append(steps, finding,
		step{label: label + " with " + r.off().String(), toggle: r.off(), body: s.to, plan: true, nonEmpty: true, expect: r.absent()})
	if ev, _ := r.evidence(r.unguarded(), s.to); ev != nil {
		steps = append(steps, *ev)
	}
	return steps
}

// evidenceSteps send the evidence request of body with t. When Azure
// applies it, the state keeps the applied body, so they remove the resource
// and, for a change script, set the case up again from scratch under a fresh
// name, as a soft-deleted resource such as a Key Vault keeps its name. They
// return the name suffix of the steps after them.
func (r *runner) evidenceSteps(t toggle, body M) ([]step, string) {
	ev, applied := r.evidence(t, body)
	if ev == nil {
		return nil, ""
	}
	steps := []step{*ev}
	if !applied {
		return steps, ""
	}
	const suffix = "2"
	steps = append(steps, step{label: "remove the resource", toggle: on()})
	if r.c.Script.change() {
		for _, st := range r.setup() {
			st.suffix = suffix
			steps = append(steps, st)
		}
	}
	return steps, suffix
}

func (r *runner) replaceSteps() []step {
	s := r.c.Script
	steps := append(r.setup(),
		step{label: "plan the change with " + r.off().String(), toggle: r.off(), body: s.to, plan: true, nonEmpty: true,
			action: plancheck.ResourceActionUpdate, expect: r.absent()})
	evidence, suffix := r.evidenceSteps(r.unguarded(), s.to)
	return append(append(steps, evidence...), step{label: "replace with " + on().String(), toggle: on(), body: s.to, suffix: suffix,
		action: plancheck.ResourceActionReplace, expect: []expectation{{summary: summaryReplace, rules: r.c.Rules, fragment: s.expect}}})
}

func (r *runner) keepSteps() []step {
	s := r.c.Script
	return append(r.setup(),
		step{label: "update with " + on().String(), toggle: on(), body: s.to, action: plancheck.ResourceActionUpdate, expect: r.absent()})
}

// requestSteps send the request with the rules off, then with them on: the
// plan reports the request edit and the checks hold after it. For a
// NullShowsDiff script, the plan after it updates the resource.
func (r *runner) requestSteps() []step {
	s := r.c.Script
	adjusted := []expectation{{summary: summaryAdjusted, rules: r.c.Rules}}
	apply := step{label: "update with " + on().String(), toggle: on(), body: s.to,
		action: plancheck.ResourceActionUpdate, checks: s.checks, expect: adjusted}
	if s.nullShowsDiff {
		apply.nonEmpty, apply.after = true, plancheck.ResourceActionUpdate
	}
	evidence, suffix := r.evidenceSteps(r.off(), s.to)
	if !s.change() {
		// Create under another name: an evidence create Azure applied leaves
		// a soft-deleted resource holding the first.
		apply.label, apply.suffix, apply.action = "create with "+on().String(), "2", plancheck.ResourceActionCreate
		return append(evidence, apply)
	}
	apply.suffix = suffix
	return append(append(r.setup(), evidence...), apply)
}

// genuineChanges plan the script's changed body of each rule with t: a real
// change of the rule's property still plans an update, so the rule does not
// hide every difference.
func (r *runner) genuineChanges(t toggle) []step {
	var steps []step
	for _, id := range r.c.Rules {
		steps = append(steps, step{label: fmt.Sprintf("plan a genuine change of rule %s with %s", id, t), toggle: t, body: r.c.Script.changed[id],
			plan: true, nonEmpty: true, action: plancheck.ResourceActionUpdate})
	}
	return steps
}

func (r *runner) noDriftSteps() []step {
	s := r.c.Script
	steps := []step{{label: "create with " + on().String(), toggle: on(), body: s.to, checks: s.checks}}
	steps = append(steps, r.genuineChanges(on())...)
	return append(steps, step{label: "refresh with " + r.off().String(), toggle: r.off(), body: s.to, plan: true, nonEmpty: true})
}

// noDiffSteps have another client write from, past the checks of the
// provider: every step skips them, so schema_validation_enabled stays put.
func (r *runner) noDiffSteps() []step {
	s := r.c.Script
	direct := unchecked()
	steps := []step{
		{label: "create from with " + direct.String(), toggle: direct, body: s.from, checks: s.checks},
		{label: "plan to with " + direct.String(), toggle: direct, body: s.to, plan: true},
	}
	steps = append(steps, r.genuineChanges(direct)...)
	return append(steps, step{label: "plan to with " + r.unguarded().String(), toggle: r.unguarded(), body: s.to, plan: true, nonEmpty: true})
}
