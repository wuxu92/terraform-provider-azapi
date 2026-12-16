package acceptance

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Azure/terraform-provider-azapi/internal/azure"
	aztypes "github.com/Azure/terraform-provider-azapi/internal/azure/types"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/services/dynamic"
	"github.com/Azure/terraform-provider-azapi/utils"
)

// RequireCoverage checks, without Azure, that suites cover declarations, the
// plugins of one service:
//
//   - every enforced plugin has a suite, and no suite is for an advisory one;
//   - every rule of every verified version piece is the rule of a case;
//   - each case is well formed and its configuration renders;
//   - each case holds when evaluated offline against the plugin engine, the
//     way azapi_resource drives it; and
//   - removing any one Validate check, Transition, Retired value, Defaults
//     entry or Versioned set from a plugin makes some case fail.
func RequireCoverage(t *testing.T, declarations []plugins.Plugin, suites ...Suite) {
	t.Helper()
	used := make([]bool, len(suites))
	for _, p := range declarations {
		var found []int
		for i, s := range suites {
			if strings.EqualFold(s.Plugin.Type, p.Type) && s.Plugin.Versions == p.Versions {
				found = append(found, i)
			}
		}
		for _, i := range found {
			used[i] = true
		}
		switch {
		case !p.Enforce && len(found) != 0:
			t.Errorf("%s %s is advisory: acceptance suites are for enforced plugins only", p.Type, p.Versions)
		case p.Enforce && len(found) == 0:
			t.Errorf("%s %s is enforced but has no acceptance suite", p.Type, p.Versions)
		case len(found) > 1:
			t.Errorf("%s %s has %d acceptance suites; merge them", p.Type, p.Versions, len(found))
		}
	}
	for i, s := range suites {
		if !used[i] {
			t.Errorf("suite for %s %s: the plugin is not one of the service's declarations", s.Plugin.Type, s.Plugin.Versions)
		}
		if !s.Plugin.Enforce {
			continue
		}
		for _, problem := range s.problems() {
			t.Errorf("%s: %s", s.Plugin.Type, problem)
		}
	}
}

func (s Suite) problems() []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	registry, err := plugins.NewRegistry(s.Plugin)
	if err != nil {
		return []string{err.Error()}
	}
	names := map[string]bool{}
	covered := map[*plugins.Plugin]map[string]bool{}
	for _, c := range s.Cases {
		prefix := fmt.Sprintf("case %q", c.Name)
		switch {
		case c.Name == "":
			add("a case has no name")
		case names[c.Name]:
			add("%s: the name is used twice", prefix)
		case c.Name == s.gatingCase().Name:
			add("%s: the name is the generated gating case's", prefix)
		}
		names[c.Name] = true
		if len(c.Rules) == 0 {
			add("%s: Rules is empty", prefix)
		}
		if c.Offline != "" && c.Expensive {
			add("%s: an offline case is not expensive", prefix)
		}
		for _, p := range c.validateScript() {
			add("%s: %s", prefix, p)
		}
		version := s.version(c)
		piece := registry.Lookup(s.Plugin.Type, version)
		if piece == nil {
			add("%s: the plugin does not cover API version %s", prefix, version)
			continue
		}
		if !piece.Verified(version) {
			add("%s: the plugin is not verified with API version %s", prefix, version)
		}
		infos := ruleInfos(piece)
		for _, id := range c.Rules {
			info, ok := infos[id]
			if !ok {
				add("%s: no rule has ID %q at API version %s", prefix, id, version)
				continue
			}
			if err := kindFits(c.Script.kind, info); err != nil {
				add("%s: rule %s: %v", prefix, id, err)
			}
			if covered[piece] == nil {
				covered[piece] = map[string]bool{}
			}
			covered[piece][id] = true
		}
		if c.Offline == "" {
			if err := s.renders(c, version); err != nil {
				add("%s: %v", prefix, err)
			}
		}
		if c.Script.evidence.kind == evidenceRejects {
			if _, err := regexp.Compile(c.Script.evidence.pattern); err != nil {
				add("%s: AzureRejects pattern: %v", prefix, err)
			}
		}
		if err := s.dry(piece, version, c); err != nil {
			add("%s: offline evaluation: %v", prefix, err)
		}
	}

	for _, piece := range registry.Plugins() {
		if !pieceVerified(piece) {
			continue
		}
		for _, info := range piece.RuleInfos() {
			if !covered[piece][info.ID] {
				add("rule %s (%s) at API versions %s has no case", info.ID, info.Summary, piece.Versions)
			}
		}
	}

	if s.Gating == nil {
		add("Gating is not set")
	} else if err := s.dryGating(registry); err != nil {
		add("Gating: %v", err)
	}

	if len(problems) == 0 {
		for _, m := range mutants(s.Plugin) {
			if !s.detects(m) {
				add("no case detects %s", m.label)
			}
		}
	}
	return problems
}

// pieceVerified reports whether a piece holds some version the plugin is
// verified with.
func pieceVerified(p *plugins.Plugin) bool {
	if p.Versions.From == "" {
		return true
	}
	return p.Verified(p.Versions.From)
}

func ruleInfos(p *plugins.Plugin) map[string]plugins.RuleInfo {
	out := map[string]plugins.RuleInfo{}
	for _, info := range p.RuleInfos() {
		out[info.ID] = info
	}
	return out
}

// kindFits reports whether a script can exercise a rule.
func kindFits(k scriptKind, info plugins.RuleInfo) error {
	switch k {
	case flagsOnCreate, warnsOnCreate, rejectsChange, warnsOnChange:
		if info.Effect == plugins.EffectDiagnostics || info.Effect == plugins.EffectReplace {
			return nil
		}
	case replacesOnChange:
		if info.Effect == plugins.EffectReplace {
			return nil
		}
	case keepsInPlace:
		if info.Effect == plugins.EffectReplace || info.Effect == plugins.EffectDiagnostics {
			return nil
		}
	case preserves, resends, omits, clears, sendsOnCreate:
		if info.Effect == plugins.EffectRequest && strings.HasPrefix(info.ID, requestPrefix[k]) {
			return nil
		}
	case noDrift:
		if info.Effect == plugins.EffectDrift {
			return nil
		}
	}
	return fmt.Errorf("a %s case cannot exercise a %s rule", kindNames[k], info.Effect)
}

// renders reports whether every step configuration of a live case renders.
func (s Suite) renders(c Case, version string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the configuration does not render: %v", r)
		}
	}()
	d := offlineData()
	for _, body := range []M{c.Script.from, c.Script.to} {
		if body != nil {
			s.config(d, version, on(), body, s.resourceName(d, c), c.extra(d, c.Script.checks))
		}
	}
	return nil
}

// evaluation is what azapi_resource does with one plan of a body, offline.
type evaluation struct {
	findings []plugins.Finding
	replace  []plugins.Finding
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

// evaluate plans body with t: a create when from is nil, otherwise an update
// of the resource created with from and every rule on.
func (s Suite) evaluate(p *plugins.Plugin, c Case, version string, t toggle, from, body M) evaluation {
	a := plugins.Activate(p, version, t.policy(p.Type), t.resourceMode())
	if a == nil {
		return evaluation{}
	}
	var e evaluation
	e.findings = append(e.findings, a.Unsupported()...)
	e.findings = append(e.findings, a.Denied()...)
	planned := s.doc(c, body)
	if !t.noSchema {
		def, _ := azure.GetResourceDefinition(p.Type, version)
		if c.Offline == "" {
			// Offline cases model remote states no live configuration
			// produces, which the embedded schema need not accept.
			e.findings = append(e.findings, schemaFindings(def, planned)...)
		}
		e.findings = append(e.findings, a.Validate(planned, def)...)
	}
	d := plugins.Diff{Planned: planned, Date: time.Now().UTC().Format(time.DateOnly)}
	var owned []string
	var prior map[string]any
	if from != nil {
		prior = s.doc(c, from)
		d.Prior = prior
		d.Remote = p.RemoteDocument(deepCopy(prior))
		if on := plugins.Activate(p, version, on().policy(p.Type), plugins.ModeFull); on != nil {
			owned = on.OwnedPaths(prior)
		}
	}
	result := a.PlanDiff(d)
	e.findings = append(e.findings, result.Findings...)
	if from != nil {
		e.changed = !reflect.DeepEqual(normalize(prior), normalize(planned))
		if !e.changed {
			return e
		}
		if len(result.Replace) != 0 {
			e.replace = result.Replace
			return e
		}
	}
	e.edits = a.PlannedEdits(deepCopy(planned).(map[string]any), from != nil, owned)
	put := &plugins.Put{Body: deepCopy(planned).(map[string]any), Update: from != nil, Owned: owned}
	if from != nil && a.PutNeedsRemote(put.Body, owned) {
		put.Remote = deepCopy(prior).(map[string]any)
	}
	e.put = a.PreparePut(put)
	return e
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

// withoutUnknown replaces Unknown values, which schema validation skips, by
// null.
func withoutUnknown(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = withoutUnknown(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = withoutUnknown(e)
		}
		return out
	}
	if plugins.IsUnknown(v) {
		return nil
	}
	return v
}

// drifts reports whether the body Azure returns, remote applied to body,
// shows a difference from body with t.
func (s Suite) drifts(p *plugins.Plugin, version string, t toggle, from, body M, remote []RemoteCheck) (bool, error) {
	config := s.requestBody(body)
	returned := deepCopy(config).(map[string]any)
	if from != nil {
		returned = s.requestBody(from)
	}
	for _, rc := range remote {
		if err := rc.apply(returned); err != nil {
			return false, err
		}
	}
	option := utils.UpdateJsonOption{IgnoreMissingProperty: true}
	if a := plugins.Activate(p, version, t.policy(p.Type), t.resourceMode()); a != nil && a.Runs(plugins.EffectDrift) {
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

// dry evaluates case c offline against p, the piece for version.
func (s Suite) dry(p *plugins.Plugin, version string, c Case) error {
	sc := c.Script
	rules := c.Rules
	on, off, raw := on(), ruleOff(rules...), unchecked(rules...)
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	clean := func(label string, e evaluation) {
		if errs := e.errors(); len(errs) != 0 {
			fail("%s plans with errors: %s", label, listFindings(errs))
		}
	}
	if sc.from != nil && c.Offline == "" && sc.kind != noDrift {
		clean("creating from", s.evaluate(p, c, version, on, nil, sc.from))
	}
	if sc.kind == noDrift {
		clean("creating", s.evaluate(p, c, version, on, nil, sc.to))
		if d, err := s.drifts(p, version, on, sc.from, sc.to, sc.checks); err != nil {
			fail("%v", err)
		} else if d {
			fail("the remote body drifts with every rule on")
		}
		for _, id := range rules {
			if d, _ := s.drifts(p, version, ruleOff(id), sc.from, sc.to, sc.checks); !d {
				fail("the remote body does not drift with rule %s off", id)
			}
		}
		return joinProblems(problems)
	}

	got := s.evaluate(p, c, version, on, sc.from, sc.to)
	offEval := s.evaluate(p, c, version, off, sc.from, sc.to)
	if sc.from != nil && !got.changed {
		fail("to does not change the body")
	}
	switch sc.kind {
	case flagsOnCreate, warnsOnCreate, rejectsChange, warnsOnChange:
		want := sc.severity()
		matched := false
		for _, id := range rules {
			fired := false
			for _, f := range got.findings {
				if f.Rule == id && f.Severity == want {
					fired = true
					matched = matched || strings.Contains(detailLine(f), sc.expect)
				}
			}
			if !fired {
				fail("rule %s reports no %s; findings: %s", id, severityName(want), listFindings(got.findings))
			}
		}
		if !matched {
			fail("no finding of the rules contains %q; findings: %s", sc.expect, listFindings(got.findings))
		}
		if want == plugins.Warning {
			clean("planning with every rule on", got)
		}
		clean("planning with "+off.String(), offEval)
		if len(offEval.replace) != 0 {
			fail("with %s the change replaces: %s", off, listFindings(offEval.replace))
		}
		if sc.evidence.kind != evidenceNone {
			clean("sending with "+raw.String(), s.evaluate(p, c, version, raw, sc.from, sc.to))
		}

	case replacesOnChange:
		for _, id := range rules {
			if !hasRule(got.replace, id) {
				fail("rule %s does not replace; replacements: %s", id, listFindings(got.replace))
			}
		}
		if sc.expect != "" && !slices.ContainsFunc(got.replace, func(f plugins.Finding) bool {
			return slices.Contains(rules, f.Rule) && strings.Contains(detailLine(f), sc.expect)
		}) {
			fail("no replacement of the rules contains %q; replacements: %s", sc.expect, listFindings(got.replace))
		}
		clean("planning with every rule on", got)
		clean("planning with "+off.String(), offEval)
		if len(offEval.replace) != 0 {
			fail("with %s the change still replaces: %s", off, listFindings(offEval.replace))
		}
		clean("sending with "+raw.String(), s.evaluate(p, c, version, raw, sc.from, sc.to))

	case keepsInPlace:
		clean("planning with every rule on", got)
		if len(got.replace) != 0 {
			fail("the change replaces: %s", listFindings(got.replace))
		}

	case preserves, resends, omits, clears, sendsOnCreate:
		clean("planning with every rule on", got)
		if len(got.replace) != 0 {
			fail("the change replaces: %s", listFindings(got.replace))
		}
		for _, id := range rules {
			if !hasRule(got.edits, id) {
				fail("rule %s plans no request edit; edits: %s", id, listFindings(got.edits))
			}
			if !hasRule(got.put, id) {
				fail("rule %s makes no request edit; edits: %s", id, listFindings(got.put))
			}
		}
		clean("planning with "+off.String(), offEval)
		if sc.from != nil {
			if err := s.siblingChange(p, c, sc.from, sc.to); err != nil {
				fail("%v", err)
			}
		}
	}
	return joinProblems(problems)
}

// siblingChange reports an update that changes only the rules' properties:
// the live case could not tell the update applied.
func (s Suite) siblingChange(p *plugins.Plugin, c Case, from, to M) error {
	infos := ruleInfos(p)
	rules := c.Rules
	a, b := s.doc(c, from), s.doc(c, to)
	for _, id := range rules {
		plugins.Delete(a, infos[id].Path)
		plugins.Delete(b, infos[id].Path)
	}
	if reflect.DeepEqual(normalize(a), normalize(b)) {
		return fmt.Errorf("to changes nothing besides the rules' properties; change a sibling property so the update shows")
	}
	return nil
}

func (s Suite) dryGating(r *plugins.Registry) error {
	version := s.version(Case{})
	p := r.Lookup(s.Plugin.Type, version)
	if p == nil {
		return fmt.Errorf("the plugin does not cover API version %s", version)
	}
	inherit := s.evaluate(p, Case{}, version, toggle{}, nil, s.Gating)
	if len(inherit.errors()) == 0 {
		return fmt.Errorf("the body plans without errors with resource_plugin inherited")
	}
	return nil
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

// mutant is a declaration with one piece of its rules removed.
type mutant struct {
	label  string
	plugin plugins.Plugin
}

// detects reports whether some case fails against m.
func (s Suite) detects(m mutant) bool {
	registry, err := plugins.NewRegistry(m.plugin)
	if err != nil {
		// A mutant the registry rejects cannot ship.
		return true
	}
	ms := s
	ms.Plugin = m.plugin
	for _, c := range s.Cases {
		version := s.version(c)
		piece := registry.Lookup(s.Plugin.Type, version)
		if piece == nil {
			return true
		}
		infos := ruleInfos(piece)
		for _, id := range c.Rules {
			if _, ok := infos[id]; !ok {
				return true
			}
		}
		if ms.dry(piece, version, c) != nil {
			return true
		}
	}
	return false
}

// mutants returns p with each Validate check, Transition, Retired value,
// Defaults entry and Versioned set removed in turn, also inside each
// Versioned set.
func mutants(p plugins.Plugin) []mutant {
	var out []mutant
	for _, rm := range ruleMutants(p.Rules) {
		m := p
		m.Rules = rm.rules
		out = append(out, mutant{label: rm.label, plugin: m})
	}
	for i, v := range p.Versioned {
		m := p
		m.Versioned = slices.Delete(slices.Clone(p.Versioned), i, i+1)
		out = append(out, mutant{label: fmt.Sprintf("the Versioned rules for %s", v.Versions), plugin: m})
		for _, rm := range ruleMutants(v.Rules) {
			m := p
			m.Versioned = slices.Clone(p.Versioned)
			m.Versioned[i].Rules = rm.rules
			out = append(out, mutant{label: fmt.Sprintf("%s in the Versioned rules for %s", rm.label, v.Versions), plugin: m})
		}
	}
	return out
}

type rulesMutant struct {
	label string
	rules plugins.Rules
}

func ruleMutants(r plugins.Rules) []rulesMutant {
	var out []rulesMutant
	for _, at := range sortedKeys(r.Validate) {
		for i := range r.Validate[at] {
			m := r
			m.Validate = withoutElement(r.Validate, at, i)
			out = append(out, rulesMutant{label: fmt.Sprintf("Validate check %d of %s", i+1, at), rules: m})
		}
	}
	for _, at := range sortedKeys(r.Transitions) {
		for i := range r.Transitions[at] {
			m := r
			m.Transitions = withoutElement(r.Transitions, at, i)
			out = append(out, rulesMutant{label: fmt.Sprintf("Transition %d of %s", i+1, at), rules: m})
		}
	}
	for i, ret := range r.Retired {
		for j, v := range ret.Values {
			m := r
			m.Retired = slices.Clone(r.Retired)
			if len(ret.Values) == 1 {
				m.Retired = slices.Delete(m.Retired, i, i+1)
			} else {
				m.Retired[i].Values = slices.Delete(slices.Clone(ret.Values), j, j+1)
			}
			out = append(out, rulesMutant{label: fmt.Sprintf("retired value %s of %s", v, ret.Path), rules: m})
		}
	}
	for _, at := range sortedKeys(r.Defaults) {
		m := r
		m.Defaults = make(map[string]any, len(r.Defaults)-1)
		for k, v := range r.Defaults {
			if k != at {
				m.Defaults[k] = v
			}
		}
		out = append(out, rulesMutant{label: fmt.Sprintf("the default of %s", at), rules: m})
	}
	return out
}

// withoutElement returns a copy of m without element i of m[key], and
// without key when that empties it.
func withoutElement[V any](m map[string][]V, key string, i int) map[string][]V {
	out := make(map[string][]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	rest := slices.Delete(slices.Clone(m[key]), i, i+1)
	if len(rest) == 0 {
		delete(out, key)
	} else {
		out[key] = rest
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
