package acceptance

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/Azure/terraform-provider-azapi/internal/azure"
	aztypes "github.com/Azure/terraform-provider-azapi/internal/azure/types"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/services/dynamic"
	"github.com/Azure/terraform-provider-azapi/utils"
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

// edges plans the generated edge variants of req, whose plan with every rule
// on is got. The variants of a rule's value plan on past validation errors,
// so that a property the schema requires is checked too, and set every
// element of an array the rule's path goes through:
//
//   - each rule's value unknown until apply: the rule reports nothing and
//     plans no request edit, as it cannot tell yet (it may plan a
//     replacement: the value may change);
//   - each rule's value removed from to, or null: the rule reports nothing
//     and plans no replacement, as removing a property is how a
//     configuration stops managing it; only a transition may warn, e.g. that
//     Azure keeps the value. The request of a request rule is the same for
//     null as for the value removed;
//   - an update without the remote values azapi_resource keeps, as for a
//     resource created before the plugin: no finding, replacement or request
//     edit the update with them does not have. A null prior without them
//     never replaces, so the request edits are compared only when the update
//     with them is in place;
//   - the change planned again once applied, from to to to: no finding of
//     the case's rules that creating to does not report either, and nothing
//     replaces. azapi_resource plans no request edit for a body that does not
//     change, and neither does evaluate.
func (rp *replay) edges(req planRequest, got evaluation) {
	for _, id := range rp.c.Rules {
		info, ok := rp.info(id)
		if !ok || info.Path == "" {
			continue
		}
		at := info.Path
		if !slices.ContainsFunc(valuesAt(req.to, at), func(v any) bool { return v != nil && !plugins.IsUnknown(v) }) {
			continue
		}
		variant := func(edit func(obj map[string]any, key string)) evaluation {
			to := plugins.Copy(req.to).(map[string]any)
			eachAt(to, at, func(obj map[string]any, key string) {
				if _, ok := obj[key]; ok {
					edit(obj, key)
				}
			})
			return rp.evaluate(rp.on(), planRequest{from: req.from, to: to, throughInvalid: true})
		}
		unknown := variant(func(obj map[string]any, key string) { obj[key] = plugins.Unknown })
		if fs := append(ruleFindings(unknown.findings, id), ruleFindings(unknown.edits, id)...); len(fs) != 0 {
			rp.fail("with %s unknown until apply, rule %s reports %s", at, id, listFindings(fs))
		}
		var sent []map[string]any
		for _, how := range []string{"removed from", "null in"} {
			e := variant(func(obj map[string]any, key string) {
				if how == "null in" {
					obj[key] = nil
				} else {
					delete(obj, key)
				}
			})
			fs := ruleFindings(e.findings, id)
			if info.Kind == plugins.KindTransition {
				fs = ruleFindings(e.errors(), id)
			}
			if fs = append(fs, ruleFindings(e.planReplace, id)...); len(fs) != 0 {
				rp.fail("with %s %s to, rule %s reports %s", at, how, id, listFindings(fs))
			}
			sent = append(sent, e.sent)
		}
		if info.Effect == plugins.EffectRequest && !reflect.DeepEqual(normalize(sent[0]), normalize(sent[1])) {
			rp.fail("with %s null in to, rule %s sends %s; with it removed, %s", at, id, jsonString(sent[1]), jsonString(sent[0]))
		}
	}
	if req.from == nil {
		return
	}
	bare := rp.evaluate(rp.on(), planRequest{from: req.from, to: req.to, noRemote: true})
	extras := map[string][]plugins.Finding{
		"reports":  newFindings(bare.findings, got.findings),
		"replaces": newFindings(bare.planReplace, got.planReplace),
	}
	if len(got.replace) == 0 {
		extras["edits the request"] = newFindings(bare.edits, got.edits)
	}
	for _, label := range []string{"reports", "replaces", "edits the request"} {
		if extra := extras[label]; len(extra) != 0 {
			rp.fail("without the remote values azapi_resource keeps, the update %s %s", label, listFindings(extra))
		}
	}
	same := rp.evaluate(rp.on(), planRequest{from: req.to, to: req.to})
	created := rp.evaluate(rp.on(), planRequest{to: req.to})
	var extra []plugins.Finding
	for _, id := range rp.c.Rules {
		extra = append(extra, newFindings(ruleFindings(same.findings, id), created.findings)...)
	}
	if len(extra) != 0 {
		rp.fail("planning to again once applied reports %s", listFindings(extra))
	}
	if len(same.planReplace) != 0 {
		rp.fail("planning to again once applied replaces: %s", listFindings(same.planReplace))
	}
}

// ruleFindings returns the findings of rule id in fs.
func ruleFindings(fs []plugins.Finding, id string) []plugins.Finding {
	return slices.DeleteFunc(slices.Clone(fs), func(f plugins.Finding) bool { return f.Rule != id })
}

// newFindings returns the findings of got that base does not have.
func newFindings(got, base []plugins.Finding) []plugins.Finding {
	var out []plugins.Finding
	for _, f := range got {
		if !slices.ContainsFunc(base, func(b plugins.Finding) bool {
			return b.Rule == f.Rule && b.Path == f.Path && b.Message == f.Message
		}) {
			out = append(out, f)
		}
	}
	return out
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

// evaluation is what azapi_resource does with one plan, offline.
type evaluation struct {
	findings []plugins.Finding
	// enforced reports whether Error findings fail the plan.
	enforced bool
	// invalid reports whether validation fails the configuration, so
	// Terraform stops before the plan: findings has the validation findings
	// only, e.g. not the warning Denied returns.
	invalid bool
	// planReplace are the replacements PlanDiff returns, and replace those
	// azapi_resource plans: only for an update that changes the body.
	planReplace, replace []plugins.Finding
	// edits are the request edits the plan reports.
	edits []plugins.Finding
	// put are the edits PreparePut makes to the request, and sent the
	// request body it leaves; nil when no request is sent.
	put  []plugins.Finding
	sent map[string]any
	// changed reports whether an update changes the body.
	changed bool
}

func (e evaluation) errors() []plugins.Finding {
	var out []plugins.Finding
	for _, f := range e.findings {
		if f.Severity == plugins.Error {
			out = append(out, f)
		}
	}
	return out
}

// evaluate plans req with the toggle with.
func (rp *replay) evaluate(with toggle, req planRequest) evaluation {
	return evaluate(rp.p, rp.version, with, req, rp.c.Offline == OnlineCase, rp.on())
}

// evaluate plans req with the toggle with against p, the compiled plugin for
// version, in the order azapi_resource does: validation, which stops the
// plan on an error, then the plan and the request. creator is the toggle
// that created from. schema adds the embedded schema validation
// azapi_resource runs before the plugin; offline cases model remote states no
// live configuration produces, which the schema need not accept.
func evaluate(p *plugins.Plugin, version string, with toggle, req planRequest, schema bool, creator toggle) evaluation {
	a := plugins.Activate(p, version, with.policy(p.Type), with.resourceMode())
	if a == nil {
		return evaluation{}
	}
	e := evaluation{enforced: a.Enforced()}
	planned := req.to
	if !with.noSchema {
		def, _ := azure.GetResourceDefinition(p.Type, version)
		if schema {
			e.findings = append(e.findings, schemaFindings(def, planned)...)
		}
		validated := a.Validate(planned, def)
		e.findings = append(e.findings, validated...)
		e.invalid = len(e.findings) != len(validated) || (e.enforced && slices.ContainsFunc(validated, func(f plugins.Finding) bool {
			return f.Severity == plugins.Error
		}))
		if e.invalid && !req.throughInvalid {
			return e
		}
	}
	e.findings = append(e.findings, a.Unsupported()...)
	e.findings = append(e.findings, a.Denied()...)
	if req.from != nil {
		planned = plugins.WithoutIgnoredPaths(planned, req.from, with.ignore)
	}
	diff := plugins.Diff{Planned: planned, Date: time.Now().UTC().Format(time.DateOnly)}
	var owned []string
	update := req.from != nil
	if update {
		diff.Prior = req.from
		if !req.noRemote {
			diff.Remote = p.RemoteDocument(plugins.Copy(req.from))
		}
		if created := plugins.Activate(p, version, creator.policy(p.Type), plugins.ModeFull); created != nil {
			owned = created.OwnedPaths(req.from)
		}
	}
	result := a.PlanDiff(diff)
	e.findings = append(e.findings, result.Findings...)
	e.planReplace = result.Replace
	if update {
		e.changed = !reflect.DeepEqual(normalize(req.from), normalize(planned))
		if !e.changed {
			return e
		}
		if len(result.Replace) != 0 {
			e.replace = result.Replace
			return e
		}
	}
	e.edits = a.PlannedEdits(plugins.Copy(planned).(map[string]any), update, owned)
	put := &plugins.Put{Body: plugins.Copy(planned).(map[string]any), Update: update, Owned: owned}
	if update && a.PutNeedsRemote(put.Body, owned) {
		put.Remote = plugins.Copy(req.from).(map[string]any)
	}
	e.put = a.PreparePut(put)
	e.sent = put.Body
	return e
}

// eachAt calls fn with the object and key of each value at the rule path
// raw in doc, absent or not, every element of an array marked [] in turn. A
// path that ends in [] stands for the array.
func eachAt(doc any, raw string, fn func(obj map[string]any, key string)) {
	var walk func(v any, segs []string)
	walk = func(v any, segs []string) {
		obj, ok := v.(map[string]any)
		if !ok {
			return
		}
		key, each := strings.CutSuffix(segs[0], "[]")
		if len(segs) == 1 {
			fn(obj, key)
			return
		}
		if !each {
			walk(obj[key], segs[1:])
			return
		}
		list, _ := obj[key].([]any)
		for _, e := range list {
			walk(e, segs[1:])
		}
	}
	walk(doc, strings.Split(raw, "."))
}

// valuesAt returns the values present at the rule path raw in doc, null
// included.
func valuesAt(doc any, raw string) []any {
	var out []any
	eachAt(doc, raw, func(obj map[string]any, key string) {
		if v, ok := obj[key]; ok {
			out = append(out, v)
		}
	})
	return out
}

// sameBesides reports whether a and b are the same documents but for the
// values at the rule path raw.
func sameBesides(a, b map[string]any, raw string) bool {
	a, b = plugins.Copy(a).(map[string]any), plugins.Copy(b).(map[string]any)
	for _, doc := range []map[string]any{a, b} {
		eachAt(doc, raw, func(obj map[string]any, key string) { delete(obj, key) })
	}
	return reflect.DeepEqual(normalize(a), normalize(b))
}

// schemaFindings are the errors azapi_resource's embedded schema validation
// reports for doc, as findings of the pseudo rule "schema".
func schemaFindings(def *aztypes.ResourceType, doc map[string]any) []plugins.Finding {
	if def == nil {
		return nil
	}
	b, err := json.Marshal(withoutUnknown(doc))
	if err != nil {
		return []plugins.Finding{{Rule: "schema", Severity: plugins.Error, Message: err.Error()}}
	}
	value, err := dynamic.FromJSONImplied(b)
	if err != nil {
		return []plugins.Finding{{Rule: "schema", Severity: plugins.Error, Message: err.Error()}}
	}
	var out []plugins.Finding
	for _, err := range def.Validate(value.UnderlyingValue(), "") {
		if msg := err.Error(); !strings.Contains(msg, "`location` is required") && !strings.Contains(msg, "`tags` is required") {
			out = append(out, plugins.Finding{Rule: "schema", Severity: plugins.Error, Message: "embedded schema validation: " + msg})
		}
	}
	return out
}

// drifts reports whether the body Azure returns, remote applied to body, or
// to written when it is set, shows a difference from body with the toggle
// with.
func (rp *replay) drifts(with toggle, written, body M, remote []RemoteCheck) (bool, error) {
	config := rp.s.requestBody(body)
	returned := plugins.Copy(config).(map[string]any)
	if written != nil {
		returned = rp.s.requestBody(written)
	}
	for _, rc := range remote {
		if err := rc.apply(returned); err != nil {
			return false, err
		}
	}
	option := utils.UpdateJsonOption{IgnoreMissingProperty: true}
	if a := plugins.Activate(rp.p, rp.version, with.policy(rp.p.Type), with.resourceMode()); a != nil && a.Runs(plugins.EffectDrift) {
		if a.HasEquivalent() {
			option.Equivalent = a.Equivalent
		}
		if keys := a.ListKeys(); len(keys) != 0 {
			option.ListUniqueIdProperty = keys
		}
	}
	got := utils.UpdateObject(plugins.Copy(config), returned, option)
	return !reflect.DeepEqual(normalize(got), normalize(config)), nil
}

// doc is the ARM document azapi_resource hands the plugin for body.
func (s Suite) doc(c Case, body M) map[string]any {
	d := offlineData()
	out, _ := document(s.Fixture.body(d, body)).(M)
	out["name"] = s.resourceName(d, c)
	if s.Fixture.Location && out["location"] == nil {
		out["location"] = d.LocationPrimary
	}
	return out
}

// requestBody is the body azapi_resource compares with the remote body.
func (s Suite) requestBody(body M) map[string]any {
	out, _ := document(s.Fixture.body(offlineData(), body)).(M)
	return out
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
