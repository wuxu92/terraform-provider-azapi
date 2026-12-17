package acceptance

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// replay checks one case offline against a compiled plugin, driving the
// plugin engine the way azapi_resource does. It also plans generated edge
// variants of the case: the rules' values unknown until apply or removed
// from the configuration, the remote values azapi_resource keeps missing,
// and the change planned again once applied.
type replay struct {
	s       Suite
	p       *plugins.Plugin
	c       Case
	version string
	// removed are the IDs of rules a mutant removes: they are off in every
	// plan, as if the plugin did not declare them.
	removed  []string
	problems []string
}

func (s Suite) replay(p *plugins.Plugin, version string, c Case, removed []string) (err error) {
	rp := &replay{s: s, p: p, c: c, version: version, removed: removed}
	defer func() {
		if r := recover(); r != nil {
			rp.fail("the plugin panics: %v", r)
		}
		err = joinProblems(rp.problems)
	}()
	c.Script.spec().replay(rp)
	return nil
}

func (rp *replay) fail(format string, args ...any) {
	rp.problems = append(rp.problems, fmt.Sprintf(format, args...))
}

// The toggles of a replay: on runs every rule the plugin declares, off
// disables the case's rules, and unguarded also disables schema validation.

func (rp *replay) on() toggle { return ruleOff(rp.removed...) }

func (rp *replay) off() toggle {
	return ruleOff(append(slices.Clone(rp.c.Rules), rp.removed...)...)
}

func (rp *replay) unguarded() toggle {
	with := rp.off()
	with.noSchema = true
	return with
}

// planRequest is what one plan of the resource starts from: a create of to
// when from is nil, or an update of from, created with every rule on, to to.
type planRequest struct {
	from, to map[string]any
	// noRemote plans without the remote values azapi_resource keeps, as for
	// a resource created before the plugin kept them.
	noRemote bool
	// throughInvalid plans on past validation errors, which stop
	// azapi_resource before the plan, so that the rules' findings,
	// replacements and request are seen for a body the schema rejects.
	throughInvalid bool
}

// request returns the plan request of the case bodies from and to.
func (rp *replay) planRequest(from, to M) planRequest {
	req := planRequest{to: rp.s.doc(rp.c, to)}
	if from != nil {
		req.from = rp.s.doc(rp.c, from)
	}
	return req
}

// clean fails the replay when e has errors.
func (rp *replay) clean(label string, e evaluation) {
	if errs := e.errors(); len(errs) != 0 {
		rp.fail("%s plans with errors: %s", label, listFindings(errs))
	}
}

// info returns the rule id of the replayed plugin; a mutant may lack it.
func (rp *replay) info(id string) (plugins.RuleInfo, bool) {
	info, ok := ruleInfos(rp.p)[id]
	return info, ok
}

// plan evaluates the case's change with the rules on and off, and checks
// what every change script needs: from creates cleanly and to changes it.
func (rp *replay) plan() (req planRequest, got, off evaluation) {
	script := rp.c.Script
	req = rp.planRequest(script.from, script.to)
	if script.change() && rp.c.Offline == OnlineCase {
		rp.clean("creating from", rp.evaluate(rp.on(), planRequest{to: req.from}))
	}
	got = rp.evaluate(rp.on(), req)
	off = rp.evaluate(rp.off(), req)
	if script.change() && !got.changed {
		rp.fail("to does not change the body")
	}
	return req, got, off
}

func (rp *replay) diagnostic() {
	script := rp.c.Script
	req, got, off := rp.plan()
	want := script.spec().severity
	var lines []string
	for _, f := range got.findings {
		if f.Severity == want {
			lines = append(lines, detailLine(f))
		}
	}
	silent, matched := firedRules(rp.c.Rules, lines, script.expect)
	for _, id := range silent {
		rp.fail("rule %s reports no %s; findings: %s", id, severityName(want), listFindings(got.findings))
	}
	if !matched {
		rp.fail("no finding of the rules contains %q; findings: %s", script.expect, listFindings(got.findings))
	}
	if want == plugins.Warning {
		rp.clean("planning with every rule on", got)
	}
	rp.clean("planning with "+rp.off().String(), off)
	if len(off.replace) != 0 {
		rp.fail("with %s the change replaces: %s", rp.off(), listFindings(off.replace))
	}
	if script.evidence.kind != evidenceNone {
		rp.sends(req)
	}
	rp.edges(req, got)
}

// sends evaluates the off-half's evidence request, unguarded: it plans
// cleanly and sends the planned value of each rule's property. Otherwise the
// evidence would be about another request, e.g. one a request rule removes
// the value from.
func (rp *replay) sends(req planRequest) {
	e := rp.evaluate(rp.unguarded(), req)
	label := "sending with " + rp.unguarded().String()
	rp.clean(label, e)
	for _, id := range rp.c.Rules {
		info, ok := rp.info(id)
		if !ok || info.Path == "" {
			continue
		}
		want := valuesAt(req.to, info.Path)
		if len(want) == 0 {
			continue
		}
		if got := valuesAt(e.sent, info.Path); !reflect.DeepEqual(normalize(got), normalize(want)) {
			rp.fail("%s, the request has %s = %s, not the planned %s: the evidence is not about the planned value", label, info.Path, jsonString(got), jsonString(want))
		}
	}
}

func (rp *replay) replaces() {
	script := rp.c.Script
	req, got, off := rp.plan()
	for _, id := range rp.c.Rules {
		if !hasRule(got.replace, id) {
			rp.fail("rule %s does not replace; replacements: %s", id, listFindings(got.replace))
		}
	}
	if script.expect != "" && !slices.ContainsFunc(got.replace, func(f plugins.Finding) bool {
		return slices.Contains(rp.c.Rules, f.Rule) && strings.Contains(detailLine(f), script.expect)
	}) {
		rp.fail("no replacement of the rules contains %q; replacements: %s", script.expect, listFindings(got.replace))
	}
	rp.clean("planning with every rule on", got)
	rp.clean("planning with "+rp.off().String(), off)
	if len(off.replace) != 0 {
		rp.fail("with %s the change still replaces: %s", rp.off(), listFindings(off.replace))
	}
	rp.sends(req)
	rp.edges(req, got)
}

func (rp *replay) keeps() {
	req, got, _ := rp.plan()
	rp.clean("planning with every rule on", got)
	if len(got.replace) != 0 {
		rp.fail("the change replaces: %s", listFindings(got.replace))
	}
	rp.edges(req, got)
}

func (rp *replay) request() {
	script := rp.c.Script
	req, got, off := rp.plan()
	rp.clean("planning with every rule on", got)
	if len(got.replace) != 0 {
		rp.fail("the change replaces: %s", listFindings(got.replace))
	}
	for _, id := range rp.c.Rules {
		if !hasRule(got.edits, id) {
			rp.fail("rule %s plans no request edit; edits: %s", id, listFindings(got.edits))
		}
		if !hasRule(got.put, id) {
			rp.fail("rule %s makes no request edit; edits: %s", id, listFindings(got.put))
		}
	}
	rp.clean("planning with "+rp.off().String(), off)
	if script.change() {
		if err := rp.siblingChange(); err != nil {
			rp.fail("%v", err)
		}
	}
	rp.edges(req, got)
}

func (rp *replay) drift() {
	script := rp.c.Script
	rp.clean("creating", rp.evaluate(rp.on(), rp.planRequest(nil, script.to)))
	if drifted, err := rp.drifts(rp.on(), script.from, script.to, script.checks); err != nil {
		rp.fail("%v", err)
	} else if drifted {
		rp.fail("the remote body drifts with every rule on")
	}
	written := script.from
	if written == nil {
		written = script.to
	}
	for _, id := range rp.c.Rules {
		changed := script.changed[id]
		if info, ok := rp.info(id); ok && changed != nil {
			if !sameBesides(rp.s.requestBody(script.to), rp.s.requestBody(changed), info.Path) {
				rp.fail("the genuine change of rule %s changes more than %s", id, info.Path)
			}
		}
		if drifted, err := rp.drifts(rp.on(), written, changed, script.checks); err != nil {
			rp.fail("%v", err)
		} else if !drifted {
			rp.fail("the genuine change of rule %s shows no difference with every rule on: the rules hide it", id)
		}
		if drifted, err := rp.drifts(ruleOff(append([]string{id}, rp.removed...)...), script.from, script.to, script.checks); err != nil {
			rp.fail("%v", err)
		} else if !drifted {
			rp.fail("the remote body does not drift with rule %s off", id)
		}
	}
}

// siblingChange reports an update that changes only the rules' properties:
// the live case could not tell the update applied.
func (rp *replay) siblingChange() error {
	from, to := rp.s.doc(rp.c, rp.c.Script.from), rp.s.doc(rp.c, rp.c.Script.to)
	for _, id := range rp.c.Rules {
		if info, ok := rp.info(id); ok {
			plugins.Delete(from, info.Path)
			plugins.Delete(to, info.Path)
		}
	}
	if reflect.DeepEqual(normalize(from), normalize(to)) {
		return fmt.Errorf("to changes nothing besides the rules' properties; change a sibling property so the update shows")
	}
	return nil
}
func detailLine(f plugins.Finding) string {
	return fmt.Sprintf("`%s` %s. %s", f.Path, f.Message, ruleMarker(f.Rule))
}

func listFindings(fs []plugins.Finding) string {
	if len(fs) == 0 {
		return "none"
	}
	lines := make([]string, len(fs))
	for i, f := range fs {
		lines[i] = detailLine(f)
	}
	return strings.Join(lines, "; ")
}

func hasRule(fs []plugins.Finding, id string) bool {
	return slices.ContainsFunc(fs, func(f plugins.Finding) bool { return f.Rule == id })
}

func severityName(s plugins.Severity) string {
	if s == plugins.Warning {
		return "warning"
	}
	return "error"
}

func joinProblems(problems []string) error {
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("%s", strings.Join(problems, "; "))
}
