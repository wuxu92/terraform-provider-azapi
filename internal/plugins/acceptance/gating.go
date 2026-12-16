package acceptance

import (
	"cmp"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/azure"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// gatingOutcome is what a plan of Suite.Gating shows under a gating variant.
type gatingOutcome int

const (
	// gatesOut: no rule of the plugin reports.
	gatesOut gatingOutcome = iota
	// reportsError: the plugin's error fails the plan.
	reportsError
	// reportsUnverified: the plugin is not verified for the API version,
	// so its error is a warning and the plan continues.
	reportsUnverified
	// failsPolicy: the provider rejects its resource_plugins block.
	failsPolicy
	// plansClean: no rule reports an error.
	plansClean
)

// gatingVariant is a provider policy, resource_plugin and API version under
// which the generated gating case plans Suite.Gating.
type gatingVariant struct {
	label   string
	toggle  toggle
	version string
	// body is planned instead of Gating, when set.
	body    M
	outcome gatingOutcome
	// denied is a fragment of the warning that names effects that do not
	// run, when one is expected.
	denied string
}

// planned is the body gv plans.
func (gv gatingVariant) planned(s Suite) M {
	if gv.body != nil {
		return gv.body
	}
	return s.Gating
}

// policyError is what the provider reports for a disabled rule no plugin
// declares.
const policyError = "no rule has ID"

// gatingVariants are the variants for the suite's plugin. The registry is
// the suite's: a variant whose API version no plugin covers gates out.
func (s Suite) gatingVariants(r *plugins.Registry) []gatingVariant {
	through := s.Plugin.VerifiedThrough
	unknownRule := ruleOff(gatingRule)
	unknownRule.mode = ""
	noEffects := on()
	noEffects.noEffects = true
	out := []gatingVariant{
		{label: "plugins disabled", toggle: toggle{pluginsOff: true}, outcome: gatesOut},
		{label: "resource_plugin = off", toggle: toggle{mode: plugins.ModeOff}, outcome: gatesOut},
		{label: "resource_plugin inherited", toggle: toggle{}, outcome: reportsError},
		{label: "an unknown disabled rule", toggle: unknownRule, outcome: failsPolicy},
	}
	p := r.Lookup(s.Plugin.Type, through)
	effects := p != nil && slices.ContainsFunc(p.RuleInfos(), func(info plugins.RuleInfo) bool {
		return info.Effect != plugins.EffectDiagnostics
	})
	if effects {
		out = append(out, gatingVariant{label: "no allowed_effects", toggle: noEffects, outcome: reportsError})
		// Terraform stops at Gating's error before the plan, which reports
		// the effects that do not run; a valid body shows the warning.
		if body := s.validBody(); body != nil {
			out = append(out, gatingVariant{label: "no allowed_effects and a valid body", toggle: noEffects, body: body,
				outcome: plansClean, denied: "resource_plugins.allowed_effects does not allow"})
		}
	}
	if v := s.laterVersion(r); v != "" {
		gv := gatingVariant{label: "API version " + v + " after VerifiedThrough", toggle: on(), version: v, outcome: reportsUnverified}
		if effects {
			gv.denied = fmt.Sprintf("the plugin is verified through API version %s only", through)
		}
		out = append(out, gv)
	}
	if v := s.previewVersion(); v != "" {
		gv := gatingVariant{label: "preview API version " + v, toggle: on(), version: v, outcome: gatesOut}
		if cp := r.Lookup(s.Plugin.Type, v); cp != nil {
			gv.outcome = reportsUnverified
			if cp.Verified(v) {
				gv.outcome = reportsError
			}
		}
		out = append(out, gv)
	}
	return out
}

// validBody is the from of the first live change case that needs nothing
// of its own: a body that creates without errors.
func (s Suite) validBody() M {
	for _, c := range s.Cases {
		if c.Offline == OnlineCase && c.Script.change() && c.Template == nil && c.ResourceName == "" && c.Version == "" {
			return c.Script.from
		}
	}
	return nil
}

// laterVersion is the earliest stable API version with an embedded schema
// that is later than the plugin's VerifiedThrough and that the plugin
// covers, or "".
func (s Suite) laterVersion(r *plugins.Registry) string {
	var out string
	for _, v := range azure.GetApiVersions(s.Plugin.Type) {
		if plugins.IsPrerelease(v) || v <= s.Plugin.VerifiedThrough || r.Lookup(s.Plugin.Type, v) == nil {
			continue
		}
		if out == "" || v < out {
			out = v
		}
	}
	return out
}

// previewVersion is the latest prerelease API version with an embedded
// schema in the plugin's version range, or "": a plugin covers previews only
// with Previews.
func (s Suite) previewVersion() string {
	var out string
	for _, v := range azure.GetApiVersions(s.Plugin.Type) {
		if plugins.IsPrerelease(v) && s.Plugin.Versions.Contains(v) && v > out {
			out = v
		}
	}
	return out
}

// gatingCases are the generated live cases of the suite: "policy" plans
// Gating under every gating variant, and "ignoreBodyChanges" checks that a
// change of an ignored path triggers no rule.
func (s Suite) gatingCases() []liveCase {
	r, err := plugins.NewRegistry(s.Plugin)
	if err != nil {
		return nil
	}
	out := []liveCase{{name: "policy", steps: func(rn *runner) []step { return s.policySteps(rn, r) }}}
	if c, ignored, ok := s.ignoreCase(); ok {
		out = append(out, liveCase{name: "ignoreBodyChanges", c: c, steps: func(rn *runner) []step { return ignoreSteps(rn, ignored) }})
	}
	return out
}

func (s Suite) policySteps(rn *runner, r *plugins.Registry) []step {
	var ids []string
	if p := r.Lookup(s.Plugin.Type, s.Plugin.VerifiedThrough); p != nil {
		for _, info := range p.RuleInfos() {
			ids = append(ids, info.ID)
		}
	}
	var steps []step
	for _, gv := range s.gatingVariants(r) {
		st := step{label: "plan with " + gv.label, version: gv.version, toggle: gv.toggle, body: gv.planned(s), plan: true, nonEmpty: true}
		reported := s.gatingErrors(r, gv)
		switch gv.outcome {
		case gatesOut:
			st.expect = []expectation{{rules: ids, absent: true}}
		case plansClean:
		case reportsError:
			st.err = errorPattern(summaryInvalid, reported)
			st.expect = []expectation{{summary: summaryInvalid, rules: reported}}
		case reportsUnverified:
			st.expect = []expectation{{summary: summaryUnverified, rules: reported}}
		case failsPolicy:
			st.err = regexp.MustCompile(policyError)
		}
		if gv.denied != "" {
			st.expect = append(st.expect, expectation{summary: summaryWarning, fragment: gv.denied})
		}
		steps = append(steps, st)
	}
	return steps
}

// gatingErrors are the IDs of the rules that report an error for Gating
// under gv, offline.
func (s Suite) gatingErrors(r *plugins.Registry, gv gatingVariant) []string {
	version := cmp.Or(gv.version, s.Plugin.VerifiedThrough)
	p := r.Lookup(s.Plugin.Type, version)
	if p == nil {
		return nil
	}
	var ids []string
	for _, f := range evaluate(p, version, gv.toggle, change{to: s.doc(Case{}, gv.planned(s))}, true, on()).errors() {
		if f.Rule != "" && !slices.Contains(ids, f.Rule) {
			ids = append(ids, f.Rule)
		}
	}
	return ids
}

// replayGating checks every gating variant offline, and the generated
// ignoreBodyChanges case.
func (s Suite) replayGating(r *plugins.Registry) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	for _, gv := range s.gatingVariants(r) {
		doc := s.doc(Case{}, gv.planned(s))
		version := cmp.Or(gv.version, s.Plugin.VerifiedThrough)
		def, _ := azure.GetResourceDefinition(s.Plugin.Type, version)
		if errs := schemaFindings(def, doc); len(errs) != 0 {
			add("with %s: the body fails the embedded schema: %s", gv.label, listFindings(errs))
		}
		if gv.outcome == failsPolicy {
			errs := gv.toggle.policy(s.Plugin.Type).Validate(r)
			if !slices.ContainsFunc(errs, func(err error) bool { return strings.Contains(err.Error(), policyError) }) {
				add("with %s: the policy validates", gv.label)
			}
			continue
		}
		var e evaluation
		if p := r.Lookup(s.Plugin.Type, version); p != nil {
			e = evaluate(p, version, gv.toggle, change{to: doc}, true, on())
		}
		errs := slices.DeleteFunc(e.errors(), func(f plugins.Finding) bool { return f.Rule == "" })
		switch gv.outcome {
		case gatesOut:
			if len(e.findings) != 0 {
				add("with %s: the plugin still reports %s", gv.label, listFindings(e.findings))
			}
		case plansClean:
			if len(e.errors()) != 0 {
				add("with %s: the body plans with errors: %s", gv.label, listFindings(e.errors()))
			}
		case reportsError, reportsUnverified:
			if len(errs) == 0 {
				add("with %s: Gating plans without rule errors", gv.label)
			} else if e.enforced != (gv.outcome == reportsError) {
				add("with %s: the plugin's errors are enforced %t", gv.label, e.enforced)
			}
		}
		if gv.denied != "" && (e.invalid || !slices.ContainsFunc(e.findings, func(f plugins.Finding) bool {
			return f.Rule == "" && strings.Contains(f.Message, gv.denied)
		})) {
			add("with %s: no warning contains %q; findings: %s", gv.label, gv.denied, listFindings(e.findings))
		}
	}
	if c, ignored, ok := s.ignoreCase(); ok {
		p := r.Lookup(s.Plugin.Type, s.version(c))
		ch := change{from: s.doc(c, c.Script.from), to: s.doc(c, c.Script.to)}
		t := on()
		t.ignore = ignored
		e := evaluate(p, s.version(c), t, ch, true, t)
		if fs := slices.DeleteFunc(slices.Clone(e.findings), func(f plugins.Finding) bool { return !slices.Contains(c.Rules, f.Rule) }); len(fs) != 0 {
			add("ignoreBodyChanges: with %v ignored, case %q still reports %s", ignored, c.Name, listFindings(fs))
		}
		if len(e.planReplace) != 0 {
			add("ignoreBodyChanges: with %v ignored, case %q still replaces: %s", ignored, c.Name, listFindings(e.planReplace))
		}
	}
	return problems
}

// ignoreCase returns the first live case whose change ignore_body_changes
// can hide: a RejectsChange or ReplacesOnChange case whose to differs from
// from only at the rules' paths, and those paths.
func (s Suite) ignoreCase() (Case, []string, bool) {
	r, err := plugins.NewRegistry(s.Plugin)
	if err != nil {
		return Case{}, nil, false
	}
	for _, c := range s.Cases {
		if c.Offline != OnlineCase || c.Expensive || (c.Script.kind != rejectsChange && c.Script.kind != replacesOnChange) {
			continue
		}
		p := r.Lookup(s.Plugin.Type, s.version(c))
		if p == nil {
			continue
		}
		infos := ruleInfos(p)
		from, to := s.doc(c, c.Script.from), s.doc(c, c.Script.to)
		var paths []string
		for _, id := range c.Rules {
			at := infos[id].Path
			if at == "" || strings.Contains(at, "[") || slices.Contains(paths, at) {
				continue
			}
			paths = append(paths, at)
			if v, _ := plugins.Value(from, at); v != nil {
				plugins.Set(to, at, deepCopy(v))
			} else {
				plugins.Delete(to, at)
			}
		}
		if len(paths) != 0 && reflect.DeepEqual(normalize(from), normalize(to)) {
			return c, paths, true
		}
	}
	return Case{}, nil, false
}

// ignoreSteps create from with paths ignored, then plan to: the plan is
// empty and no rule of the case reports. The paths are ignored from the
// create on, as changing ignore_body_changes is itself a change.
func ignoreSteps(r *runner, paths []string) []step {
	t := on()
	t.ignore = paths
	s := r.c.Script
	return []step{
		r.create(t, s.from),
		{label: "plan the change with " + t.String(), toggle: t, body: s.to, plan: true, expect: r.absent()},
	}
}
