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
	x := &replay{s: s, p: p, c: c, version: version, removed: removed}
	defer func() {
		if r := recover(); r != nil {
			x.fail("the plugin panics: %v", r)
		}
		err = joinProblems(x.problems)
	}()
	c.Script.spec().replay(x)
	return nil
}

func (x *replay) fail(format string, args ...any) {
	x.problems = append(x.problems, fmt.Sprintf(format, args...))
}

// The toggles of a replay: on runs every rule the plugin declares, off
// disables the case's rules, and unguarded also disables schema validation.

func (x *replay) on() toggle { return ruleOff(x.removed...) }

func (x *replay) off() toggle {
	return ruleOff(append(slices.Clone(x.c.Rules), x.removed...)...)
}

func (x *replay) unguarded() toggle {
	t := x.off()
	t.noSchema = true
	return t
}

// change is one plan of the resource: a create of to when from is nil, or
// an update of from, created with every rule on, to to.
type change struct {
	from, to map[string]any
	// noRemote plans without the remote values azapi_resource keeps, as for
	// a resource created before the plugin kept them.
	noRemote bool
}

// change returns the change of the case bodies from and to.
func (x *replay) change(from, to M) change {
	ch := change{to: x.s.doc(x.c, to)}
	if from != nil {
		ch.from = x.s.doc(x.c, from)
	}
	return ch
}

// clean fails the replay when e has errors.
func (x *replay) clean(label string, e evaluation) {
	if errs := e.errors(); len(errs) != 0 {
		x.fail("%s plans with errors: %s", label, listFindings(errs))
	}
}

// plan evaluates the case's change with the rules on and off, and checks
// what every change script needs: from creates cleanly and to changes it.
func (x *replay) plan() (ch change, got, off evaluation) {
	sc := x.c.Script
	ch = x.change(sc.from, sc.to)
	if sc.change() && x.c.Offline == OnlineCase {
		x.clean("creating from", x.evaluate(x.on(), change{to: ch.from}))
	}
	got = x.evaluate(x.on(), ch)
	off = x.evaluate(x.off(), ch)
	if sc.change() && !got.changed {
		x.fail("to does not change the body")
	}
	return ch, got, off
}

func (x *replay) diagnostic() {
	sc := x.c.Script
	ch, got, off := x.plan()
	want := sc.spec().severity
	matched := false
	for _, id := range x.c.Rules {
		fired := false
		for _, f := range got.findings {
			if f.Rule == id && f.Severity == want {
				fired = true
				matched = matched || strings.Contains(detailLine(f), sc.expect)
			}
		}
		if !fired {
			x.fail("rule %s reports no %s; findings: %s", id, severityName(want), listFindings(got.findings))
		}
	}
	if !matched {
		x.fail("no finding of the rules contains %q; findings: %s", sc.expect, listFindings(got.findings))
	}
	if want == plugins.Warning {
		x.clean("planning with every rule on", got)
	}
	x.clean("planning with "+x.off().String(), off)
	if len(off.replace) != 0 {
		x.fail("with %s the change replaces: %s", x.off(), listFindings(off.replace))
	}
	if sc.evidence.kind != evidenceNone {
		x.clean("sending with "+x.unguarded().String(), x.evaluate(x.unguarded(), ch))
	}
	x.edges(ch, got)
}

func (x *replay) replaces() {
	sc := x.c.Script
	ch, got, off := x.plan()
	for _, id := range x.c.Rules {
		if !hasRule(got.replace, id) {
			x.fail("rule %s does not replace; replacements: %s", id, listFindings(got.replace))
		}
	}
	if sc.expect != "" && !slices.ContainsFunc(got.replace, func(f plugins.Finding) bool {
		return slices.Contains(x.c.Rules, f.Rule) && strings.Contains(detailLine(f), sc.expect)
	}) {
		x.fail("no replacement of the rules contains %q; replacements: %s", sc.expect, listFindings(got.replace))
	}
	x.clean("planning with every rule on", got)
	x.clean("planning with "+x.off().String(), off)
	if len(off.replace) != 0 {
		x.fail("with %s the change still replaces: %s", x.off(), listFindings(off.replace))
	}
	x.clean("sending with "+x.unguarded().String(), x.evaluate(x.unguarded(), ch))
	x.edges(ch, got)
}

func (x *replay) keeps() {
	ch, got, _ := x.plan()
	x.clean("planning with every rule on", got)
	if len(got.replace) != 0 {
		x.fail("the change replaces: %s", listFindings(got.replace))
	}
	x.edges(ch, got)
}

func (x *replay) request() {
	sc := x.c.Script
	ch, got, off := x.plan()
	x.clean("planning with every rule on", got)
	if len(got.replace) != 0 {
		x.fail("the change replaces: %s", listFindings(got.replace))
	}
	for _, id := range x.c.Rules {
		if !hasRule(got.edits, id) {
			x.fail("rule %s plans no request edit; edits: %s", id, listFindings(got.edits))
		}
		if !hasRule(got.put, id) {
			x.fail("rule %s makes no request edit; edits: %s", id, listFindings(got.put))
		}
	}
	x.clean("planning with "+x.off().String(), off)
	if sc.change() {
		if err := x.siblingChange(); err != nil {
			x.fail("%v", err)
		}
	}
	x.edges(ch, got)
}

func (x *replay) drift() {
	sc := x.c.Script
	x.clean("creating", x.evaluate(x.on(), x.change(nil, sc.to)))
	if d, err := x.drifts(x.on(), sc.from, sc.to, sc.checks); err != nil {
		x.fail("%v", err)
	} else if d {
		x.fail("the remote body drifts with every rule on")
	}
	for _, id := range x.c.Rules {
		if d, _ := x.drifts(ruleOff(append([]string{id}, x.removed...)...), sc.from, sc.to, sc.checks); !d {
			x.fail("the remote body does not drift with rule %s off", id)
		}
	}
}

// edges plans the generated edge variants of the change ch, whose plan with
// every rule on is got:
//
//   - each rule's value unknown until apply: the rule reports no error, as
//     it cannot tell yet;
//   - each rule's value removed from to: the rule reports no error, as
//     removing a property is how a configuration stops managing it;
//   - an update without the remote values azapi_resource keeps, as for a
//     resource created before the plugin: no error the update with them
//     does not report;
//   - the change planned again once applied, from to to to: no transition
//     reports and nothing replaces.
func (x *replay) edges(ch change, got evaluation) {
	infos := ruleInfos(x.p)
	for _, id := range x.c.Rules {
		at := infos[id].Path
		if strings.Contains(at, "[") {
			continue
		}
		if v, _ := plugins.Value(ch.to, at); v == nil || plugins.IsUnknown(v) {
			continue
		}
		unknown := deepCopy(ch.to).(map[string]any)
		plugins.Set(unknown, at, plugins.Unknown)
		if errs := ruleErrors(x.evaluate(x.on(), change{from: ch.from, to: unknown}), id); len(errs) != 0 {
			x.fail("with %s unknown until apply, rule %s reports %s", at, id, listFindings(errs))
		}
		removed := deepCopy(ch.to).(map[string]any)
		plugins.Delete(removed, at)
		if errs := ruleErrors(x.evaluate(x.on(), change{from: ch.from, to: removed}), id); len(errs) != 0 {
			x.fail("with %s removed from to, rule %s reports %s", at, id, listFindings(errs))
		}
	}
	if ch.from == nil {
		return
	}
	bare := x.evaluate(x.on(), change{from: ch.from, to: ch.to, noRemote: true})
	if extra := newFindings(bare.errors(), got.errors()); len(extra) != 0 {
		x.fail("without the remote values azapi_resource keeps, the update reports %s", listFindings(extra))
	}
	same := x.evaluate(x.on(), change{from: ch.to, to: ch.to})
	for _, f := range same.findings {
		if strings.HasPrefix(f.Rule, "transition:") {
			x.fail("planning to again once applied reports %s", listFindings([]plugins.Finding{f}))
		}
	}
	if len(same.planReplace) != 0 {
		x.fail("planning to again once applied replaces: %s", listFindings(same.planReplace))
	}
}

// ruleErrors returns the errors of rule id in e.
func ruleErrors(e evaluation, id string) []plugins.Finding {
	return slices.DeleteFunc(e.errors(), func(f plugins.Finding) bool { return f.Rule != id })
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
func (x *replay) siblingChange() error {
	infos := ruleInfos(x.p)
	a, b := x.s.doc(x.c, x.c.Script.from), x.s.doc(x.c, x.c.Script.to)
	for _, id := range x.c.Rules {
		plugins.Delete(a, infos[id].Path)
		plugins.Delete(b, infos[id].Path)
	}
	if reflect.DeepEqual(normalize(a), normalize(b)) {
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
	// Terraform stops before the plan: findings past validation are not
	// shown, e.g. the warning Denied returns.
	invalid bool
	// planReplace are the replacements PlanDiff returns, and replace those
	// azapi_resource plans: only for an update that changes the body.
	planReplace, replace []plugins.Finding
	// edits are the request edits the plan reports.
	edits []plugins.Finding
	// put are the edits PreparePut makes to the request.
	put []plugins.Finding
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

// evaluate plans ch with t.
func (x *replay) evaluate(t toggle, ch change) evaluation {
	return evaluate(x.p, x.version, t, ch, x.c.Offline == OnlineCase, x.on())
}

// evaluate plans ch with t against p, the compiled plugin for version. on
// is the toggle that created from. schema adds the embedded schema
// validation azapi_resource runs before the plugin; offline cases model
// remote states no live configuration produces, which the schema need not
// accept.
func evaluate(p *plugins.Plugin, version string, t toggle, ch change, schema bool, on toggle) evaluation {
	a := plugins.Activate(p, version, t.policy(p.Type), t.resourceMode())
	if a == nil {
		return evaluation{}
	}
	e := evaluation{enforced: a.Enforced()}
	planned := ch.to
	if !t.noSchema {
		def, _ := azure.GetResourceDefinition(p.Type, version)
		if schema {
			e.findings = append(e.findings, schemaFindings(def, planned)...)
		}
		validated := a.Validate(planned, def)
		e.findings = append(e.findings, validated...)
		e.invalid = len(e.findings) != len(validated) || (e.enforced && slices.ContainsFunc(validated, func(f plugins.Finding) bool {
			return f.Severity == plugins.Error
		}))
	}
	e.findings = append(e.findings, a.Unsupported()...)
	e.findings = append(e.findings, a.Denied()...)
	if ch.from != nil {
		planned = withoutIgnoredPaths(planned, ch.from, t.ignore)
	}
	d := plugins.Diff{Planned: planned, Date: time.Now().UTC().Format(time.DateOnly)}
	var owned []string
	update := ch.from != nil
	if update {
		d.Prior = ch.from
		if !ch.noRemote {
			d.Remote = p.RemoteDocument(deepCopy(ch.from))
		}
		if creator := plugins.Activate(p, version, on.policy(p.Type), plugins.ModeFull); creator != nil {
			owned = creator.OwnedPaths(ch.from)
		}
	}
	result := a.PlanDiff(d)
	e.findings = append(e.findings, result.Findings...)
	e.planReplace = result.Replace
	if update {
		e.changed = !reflect.DeepEqual(normalize(ch.from), normalize(planned))
		if !e.changed {
			return e
		}
		if len(result.Replace) != 0 {
			e.replace = result.Replace
			return e
		}
	}
	e.edits = a.PlannedEdits(deepCopy(planned).(map[string]any), update, owned)
	put := &plugins.Put{Body: deepCopy(planned).(map[string]any), Update: update, Owned: owned}
	if update && a.PutNeedsRemote(put.Body, owned) {
		put.Remote = deepCopy(ch.from).(map[string]any)
	}
	e.put = a.PreparePut(put)
	return e
}

// withoutIgnoredPaths is planned with the prior values at the paths of
// ignore_body_changes, as azapi_resource plans them.
func withoutIgnoredPaths(planned, prior map[string]any, ignored []string) map[string]any {
	if len(ignored) == 0 {
		return planned
	}
	out := deepCopy(planned).(map[string]any)
	for _, at := range ignored {
		if v, _ := plugins.Value(prior, at); v != nil {
			plugins.Set(out, at, deepCopy(v))
		} else {
			plugins.Delete(out, at)
		}
	}
	return out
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
// to from for a NoDiff script, shows a difference from body with t.
func (x *replay) drifts(t toggle, from, body M, remote []RemoteCheck) (bool, error) {
	config := x.s.requestBody(body)
	returned := deepCopy(config).(map[string]any)
	if from != nil {
		returned = x.s.requestBody(from)
	}
	for _, rc := range remote {
		if err := rc.apply(returned); err != nil {
			return false, err
		}
	}
	option := utils.UpdateJsonOption{IgnoreMissingProperty: true}
	if a := plugins.Activate(x.p, x.version, t.policy(x.p.Type), t.resourceMode()); a != nil && a.Runs(plugins.EffectDrift) {
		if a.HasEquivalent() {
			option.Equivalent = a.Equivalent
		}
		if keys := a.ListKeys(); len(keys) != 0 {
			option.ListUniqueIdProperty = keys
		}
	}
	got := utils.UpdateObject(deepCopy(config), returned, option)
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
