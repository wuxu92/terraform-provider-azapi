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
	// remote is the resource as Azure returns it before the plan; nil
	// stands for from.
	remote map[string]any
	// noRemote plans without the remote values azapi_resource keeps, as for
	// a resource created before the plugin kept them.
	noRemote bool
	// throughInvalid plans on past validation errors, which stop
	// azapi_resource before the plan, so that the rules' findings,
	// replacements and request are seen for a body the schema rejects.
	throughInvalid bool
}

// remoteBody returns the resource as Azure returns it before the plan.
func (req planRequest) remoteBody() map[string]any {
	if req.remote != nil {
		return req.remote
	}
	return req.from
}

// planRequest returns the plan request of the case bodies from and to.
func (rp *replay) planRequest(from, to M) planRequest {
	req := planRequest{to: rp.s.doc(rp.c, to)}
	if from != nil {
		req.from = rp.s.doc(rp.c, from)
	}
	return req
}

// changeRequest returns the plan request of the case's change: from to to,
// or, for a Through script, from the Through body, with the remote document
// its checks describe.
func (rp *replay) changeRequest() planRequest {
	script := rp.c.Script
	if script.through == nil {
		return rp.planRequest(script.from, script.to)
	}
	req := rp.planRequest(script.through, script.to)
	req.remote = plugins.Copy(req.from).(map[string]any)
	for _, rc := range script.throughChecks {
		if err := rc.apply(req.remote); err != nil {
			rp.fail("the Through checks: %v", err)
		}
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

// silent fails the replay when e has a finding, a replacement or a request
// edit of the case's rules, as the live recorder does for a step that
// expects no diagnostic naming them.
func (rp *replay) silent(label string, e evaluation) {
	var named []plugins.Finding
	for _, fs := range [][]plugins.Finding{e.findings, e.planReplace, e.replace, e.edits, e.put} {
		for _, f := range fs {
			if slices.Contains(rp.c.Rules, f.Rule) {
				named = append(named, f)
			}
		}
	}
	if len(named) != 0 {
		rp.fail("%s, the case's rules are not silent: %s", label, listFindings(named))
	}
}

// plan evaluates the case's change with the rules on and off, and checks
// what every change script needs: from creates cleanly, the update to a
// Through body applies in place with the case's rules silent, and to changes
// the body. An offline case's from need not create cleanly, as it may model
// a state no live configuration produces.
func (rp *replay) plan() (req planRequest, got, off evaluation) {
	script := rp.c.Script
	req = rp.changeRequest()
	if script.change() {
		created := rp.s.doc(rp.c, script.from)
		if rp.c.Offline == OnlineCase {
			rp.clean("creating from", rp.evaluate(rp.on(), planRequest{to: created}))
		}
		if script.through != nil {
			e := rp.evaluate(rp.on(), planRequest{from: created, to: req.from})
			label := "updating to the Through body"
			rp.clean(label, e)
			rp.silent(label, e)
			switch {
			case !e.changed:
				rp.fail("the Through body does not change from")
			case len(e.replace) != 0:
				rp.fail("updating to the Through body replaces: %s", listFindings(e.replace))
			}
		}
	}
	got = rp.evaluate(rp.on(), req)
	off = rp.evaluate(rp.off(), req)
	if script.change() && !got.changed {
		rp.fail("to does not change the body")
	}
	return req, got, off
}

// offHalf checks the plan with the case's rules off: it plans cleanly, in
// place, and the rules are silent.
func (rp *replay) offHalf(off evaluation) {
	label := "planning with " + rp.off().String()
	rp.clean(label, off)
	rp.silent(label, off)
	if len(off.replace) != 0 {
		rp.fail("with %s the change replaces: %s", rp.off(), listFindings(off.replace))
	}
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
	rp.offHalf(off)
	if script.evidence.kind != evidenceNone {
		rp.sends(req)
	}
	rp.edges(req, got)
}

// sends evaluates the off-half's evidence request, unguarded: it plans
// cleanly, the case's rules are silent, and it sends the planned value of
// each rule's property.
func (rp *replay) sends(req planRequest) {
	e := rp.evaluate(rp.unguarded(), req)
	label := "sending with " + rp.unguarded().String()
	rp.clean(label, e)
	rp.silent(label, e)
	rp.sendsPlanned(label, e, req)
}

// sendsPlanned fails the replay unless e sends a request with the planned
// value at each of the case's rule paths: the value to has, null included,
// or nothing when to omits it. Otherwise the evidence would be about another
// request, e.g. one a request rule adds the value to or removes it from.
func (rp *replay) sendsPlanned(label string, e evaluation, req planRequest) {
	if e.sent == nil {
		rp.fail("%s, no request is sent: the evidence is about no request", label)
		return
	}
	for _, id := range rp.c.Rules {
		info, ok := rp.info(id)
		if !ok || info.Path == "" {
			continue
		}
		if sent, want := valuesAt(e.sent, info.Path), valuesAt(req.to, info.Path); !sameJSON(sent, want) {
			rp.fail("%s, the request sends %s at %s, not the planned %s: the evidence is not about the planned value",
				label, sentValues(sent), info.Path, sentValues(want))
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
	rp.offHalf(off)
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
	rp.offHalf(off)
	rp.requests(req, got, off)
	if script.change() {
		if err := rp.siblingChange(req); err != nil {
			rp.fail("%v", err)
		}
	}
	rp.edges(req, got)
}

// requests checks what the two requests of a request case send at each
// rule's path: with the case's rules off, the evidence request sends the
// configured value, null included, or nothing when the configuration omits
// it; with every rule on, the request carries the rule's edit, so a rule
// that reports an edit it does not make fails.
func (rp *replay) requests(req planRequest, got, off evaluation) {
	rp.sendsPlanned("with "+rp.off().String(), off, req)
	if got.sent == nil {
		rp.fail("with every rule on, no request is sent")
		return
	}
	for _, id := range rp.c.Rules {
		info, ok := rp.info(id)
		if !ok {
			continue
		}
		want, edit := rp.edited(req, info)
		if sent := valuesAt(got.sent, info.Path); !sameJSON(sent, want) {
			rp.fail("with every rule on, the request sends %s at %s, not %s: rule %s does not %s", sentValues(sent), info.Path, sentValues(want), id, edit)
		}
	}
}

// sentValues describes the values a request has at a rule path.
func sentValues(values []any) string {
	if len(values) == 0 {
		return "nothing"
	}
	return jsonString(values)
}

// edited returns the values at the path of request rule info that its edit
// leaves in the request of req, and the edit.
func (rp *replay) edited(req planRequest, info plugins.RuleInfo) ([]any, string) {
	switch info.Kind {
	case plugins.KindOmitOnUpdate:
		return nil, "omit it"
	case plugins.KindClearOnRemove:
		return []any{nil}, "send null"
	case plugins.KindRequiredOnCreate:
		for _, r := range rp.p.Rules.RequiredOnCreate {
			if r.Path == info.Path {
				return []any{r.Value}, "send its value"
			}
		}
	}
	return valuesAt(req.remoteBody(), info.Path), "resend the value Azure has"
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

// siblingChange reports an update that changes no value from sets besides
// the rules' properties: the live case could not tell the update applied.
// A property only to sets does not count: once an applied evidence update
// has written it, going back to from leaves Azure's value, and to plans no
// update.
func (rp *replay) siblingChange(req planRequest) error {
	from, to := plugins.Copy(req.from).(map[string]any), plugins.Copy(req.to).(map[string]any)
	for _, id := range rp.c.Rules {
		if info, ok := rp.info(id); ok {
			plugins.Delete(from, info.Path)
			plugins.Delete(to, info.Path)
		}
	}
	if !changesSetValue(normalize(from), normalize(to)) {
		return fmt.Errorf("to changes no value from sets besides the rules' properties; change a sibling property from sets so the update shows")
	}
	return nil
}

// changesSetValue reports whether to sets a value from sets to something else.
func changesSetValue(from, to any) bool {
	fm, ok := from.(map[string]any)
	if !ok {
		return to != nil && !reflect.DeepEqual(from, to)
	}
	tm, _ := to.(map[string]any)
	for k, v := range fm {
		if v != nil && tm[k] != nil && changesSetValue(v, tm[k]) {
			return true
		}
	}
	return false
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
