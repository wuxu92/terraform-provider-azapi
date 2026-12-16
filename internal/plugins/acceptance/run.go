package acceptance

import (
	"context"
	"fmt"
	"os"
	"regexp"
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

// Run runs the live cases of s against Azure, in parallel subtests grouped by
// tier: "plan" (cases that create nothing, and the generated gating case),
// "lifecycle" and "expensive". Offline cases run in RequireCoverage only.
//
// Run skips unless TF_ACC and ARM_PLUGIN_ACC=1 are set; it needs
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
	client, err := acc.BuildTestClient()
	if err != nil {
		t.Fatalf("building the Azure client: %v", err)
	}
	tiers := map[string][]Case{"plan": {s.gatingCase()}}
	for _, c := range s.Cases {
		if tier := c.tier(); tier != "offline" {
			tiers[tier] = append(tiers[tier], c)
		}
	}
	for _, tier := range []string{"plan", "lifecycle", "expensive"} {
		cases := tiers[tier]
		if len(cases) == 0 {
			continue
		}
		t.Run(tier, func(t *testing.T) {
			if tier == "expensive" && os.Getenv(EnvExpensive) != "1" {
				t.Skipf("set %s=1 to run the expensive cases", EnvExpensive)
			}
			t.Parallel()
			for _, c := range cases {
				t.Run(c.Name, func(t *testing.T) {
					t.Parallel()
					r := &runner{suite: s, c: c, data: liveData(), version: s.version(c), client: client, rec: &recorder{}}
					r.run(t)
				})
			}
		})
	}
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

// gating is the kind of the generated case: it is not a Script a suite can
// use.
const gating scriptKind = -1

// gatingCase checks how the provider policy and resource_plugin gate the
// diagnostics of the plugin, with the suite's Gating body.
func (s Suite) gatingCase() Case {
	return Case{Name: "gating", Script: Script{kind: gating, to: s.Gating}}
}

// step is one Terraform step of a case.
type step struct {
	label  string
	toggle toggle
	// body nil leaves the resource out of the configuration.
	body   M
	suffix string
	plan   bool
	// nonEmpty expects the plan after the step to change the resource.
	nonEmpty bool
	err      *regexp.Regexp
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

func (r *runner) run(t *testing.T) {
	steps := r.steps()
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
	last := steps[len(steps)-1]
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: r.rec.factories(),
		Steps:                    tcSteps,
		CheckDestroy: func(state *terraform.State) error {
			if err := r.verify(len(steps)-1, last); err != nil {
				return err
			}
			return r.checkGone(state)
		},
	})
}

func (r *runner) testStep(t *testing.T, i int, prev *step, st step) resource.TestStep {
	ts := resource.TestStep{
		Config: r.suite.config(r.data, r.version, st.toggle, st.body, r.suite.resourceName(r.data, r.c)+st.suffix, r.c.extra(r.data, append(append([]RemoteCheck{}, st.checks...), st.outputs...))),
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
			ts.ConfigPlanChecks.PostApplyPreRefresh = []plancheck.PlanCheck{check}
		} else {
			ts.ConfigPlanChecks.PreApply = []plancheck.PlanCheck{check}
		}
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

// steps returns the steps of the case. Notation: on runs every rule, off
// disables the case's rules, raw also disables schema validation so the
// request reaches Azure.
func (r *runner) steps() []step {
	s := r.c.Script
	rules := r.c.Rules
	on, off, raw := on(), ruleOff(rules...), unchecked(rules...)
	absent := []expectation{{rules: rules, absent: true}}
	if s.kind == gating {
		return r.gatingSteps()
	}

	var steps []step
	add := func(st step) { steps = append(steps, st) }
	create := func(t toggle, body M) {
		add(step{label: "create with " + t.String(), toggle: t, body: body})
	}
	finding := func(summary string) []expectation {
		return []expectation{{summary: summary, rules: rules, fragment: s.expect}}
	}
	// evidence sends body with the case's rules off.
	evidence := func(t toggle, body M) bool {
		ev := s.evidence
		st := step{label: "evidence with " + t.String() + ": " + ev.String(), toggle: t, body: body, expect: absent}
		switch ev.kind {
		case evidenceNone:
			return false
		case evidenceRejects:
			st.err = regexp.MustCompile(ev.pattern)
		case evidenceIgnores:
			st.nonEmpty = true
			st.checks = ev.checks
		case evidenceAccepts:
			st.checks = ev.checks
		}
		add(st)
		return ev.kind != evidenceRejects
	}

	switch s.kind {
	case flagsOnCreate, warnsOnCreate:
		on := step{label: "plan with " + on.String(), toggle: on, body: s.to, plan: true, nonEmpty: true}
		if s.kind == flagsOnCreate {
			on.err = errorPattern(summaryInvalid, rules)
			on.expect = finding(summaryInvalid)
		} else {
			on.expect = finding(summaryWarning)
		}
		add(on)
		add(step{label: "plan with " + off.String(), toggle: off, body: s.to, plan: true, nonEmpty: true, expect: absent})
		evidence(raw, s.to)

	case rejectsChange, warnsOnChange:
		create(on, s.from)
		st := step{label: "plan the change with " + on.String(), toggle: on, body: s.to, plan: true, nonEmpty: true}
		if s.kind == rejectsChange {
			st.err = errorPattern(summaryInvalid, rules)
			st.expect = finding(summaryInvalid)
		} else {
			st.expect = finding(summaryWarning)
		}
		add(st)
		add(step{label: "plan the change with " + off.String(), toggle: off, body: s.to, plan: true, nonEmpty: true, expect: absent})
		evidence(raw, s.to)

	case replacesOnChange:
		create(on, s.from)
		add(step{label: "plan the change with " + off.String(), toggle: off, body: s.to, plan: true, nonEmpty: true,
			action: plancheck.ResourceActionUpdate, expect: absent})
		if evidence(raw, s.to) {
			create(on, s.from)
		}
		add(step{label: "replace with " + on.String(), toggle: on, body: s.to, action: plancheck.ResourceActionReplace,
			expect: []expectation{{summary: summaryReplace, rules: rules, fragment: s.expect}}})

	case keepsInPlace:
		create(on, s.from)
		add(step{label: "update with " + on.String(), toggle: on, body: s.to, action: plancheck.ResourceActionUpdate, expect: absent})

	case preserves, resends, omits, clears:
		create(on, s.from)
		if evidence(off, s.to) {
			create(on, s.from)
		}
		add(step{label: "update with " + on.String(), toggle: on, body: s.to, action: plancheck.ResourceActionUpdate,
			checks: s.checks, expect: []expectation{{summary: summaryAdjusted, rules: rules}}})

	case sendsOnCreate:
		if evidence(off, s.to) {
			add(step{label: "remove the resource", toggle: on})
		}
		add(step{label: "create with " + on.String(), toggle: on, body: s.to, suffix: "2", action: plancheck.ResourceActionCreate,
			checks: s.checks, expect: []expectation{{summary: summaryAdjusted, rules: rules}}})

	case noDrift:
		if s.from != nil {
			// Another client writes from, past the checks of the provider.
			// Every step skips them, so schema_validation_enabled stays put.
			raw, rawOff := unchecked(), unchecked(r.c.Rules...)
			add(step{label: "create from with " + raw.String(), toggle: raw, body: s.from, checks: s.checks})
			add(step{label: "plan to with " + raw.String(), toggle: raw, body: s.to, plan: true})
			add(step{label: "plan to with " + rawOff.String(), toggle: rawOff, body: s.to, plan: true, nonEmpty: true})
			break
		}
		add(step{label: "create with " + on.String(), toggle: on, body: s.to, checks: s.checks})
		add(step{label: "refresh with " + off.String(), toggle: off, body: s.to, plan: true, nonEmpty: true})
	}
	return steps
}

func (r *runner) gatingSteps() []step {
	body := r.c.Script.to
	inherit := toggle{}
	unknown := ruleOff(gatingRule)
	unknown.mode = ""
	var ids []string
	if p, err := r.suite.compiled(r.version); err == nil {
		for _, info := range p.RuleInfos() {
			ids = append(ids, info.ID)
		}
	}
	none := []expectation{{rules: ids, absent: true}}
	return []step{
		{label: "plan with plugins disabled", toggle: toggle{pluginsOff: true}, body: body, plan: true, nonEmpty: true, expect: none},
		{label: "plan with resource_plugin = off", toggle: toggle{mode: plugins.ModeOff}, body: body, plan: true, nonEmpty: true, expect: none},
		{label: "plan with resource_plugin inherited", toggle: inherit, body: body, plan: true, nonEmpty: true,
			err: regexp.MustCompile(regexp.QuoteMeta(summaryInvalid))},
		{label: "plan with an unknown disabled rule", toggle: unknown, body: body, plan: true, nonEmpty: true,
			err: regexp.MustCompile(`no rule has ID`)},
	}
}
