package acceptance

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/catalog"
)

// RequireCoverage checks, without Azure, that suites cover declarations, the
// plugins of one service:
//
//   - declarations are plugins the catalog registers, unchanged, and each
//     suite exercises the declaration the catalog registers for its Type,
//     one of declarations: a suite cannot test a copy that differs from what
//     the provider ships;
//   - every enforced plugin has a suite, and no suite is for an advisory one;
//   - every rule of every verified compiled plugin is the rule of a case;
//   - each case is well formed and its configuration renders;
//   - each case holds when replayed offline against the plugin engine, the
//     way azapi_resource drives it, and so do its generated edge variants
//     (see replay.edges);
//   - the generated gating variants hold offline; and
//   - every mutant of the plugin (see mutants) makes some case fail, every
//     offline case is the only case some mutant makes fail, and every
//     KeepsInPlace case fails for some mutant.
func RequireCoverage(t *testing.T, declarations []plugins.Plugin, suites ...Suite) {
	t.Helper()
	resolved := make([]Suite, 0, len(suites))
	for _, s := range suites {
		rs, err := s.resolve()
		if err != nil {
			t.Errorf("suite for %s: %v", s.Type, err)
			continue
		}
		resolved = append(resolved, rs)
	}
	used := make([]bool, len(resolved))
	for _, p := range declarations {
		if err := sameCompiled(p, catalog.Registry.Plugins()); err != nil {
			t.Errorf("%s %s: %v", p.Type, p.Versions, err)
		}
		var found []int
		for i, s := range resolved {
			if strings.EqualFold(s.plugin.Type, p.Type) && s.plugin.Versions == p.Versions {
				found = append(found, i)
				used[i] = true
			}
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
	for i, s := range resolved {
		if !used[i] {
			t.Errorf("suite for %s %s: the plugin is not one of the service's declarations", s.plugin.Type, s.plugin.Versions)
		}
		if !s.plugin.Enforce {
			continue
		}
		for _, problem := range s.problems() {
			t.Errorf("%s: %s", s.plugin.Type, problem)
		}
	}
}

func (s Suite) problems() []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	registry, err := plugins.NewRegistry(s.plugin)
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
		}
		names[c.Name] = true
		if len(c.Rules) == 0 {
			add("%s: Rules is empty", prefix)
		}
		if !c.Offline.valid() {
			add("%s: Offline is %s, not one of the Offline constants", prefix, c.Offline)
		}
		if c.Offline != OnlineCase && c.Expensive {
			add("%s: an offline case is not expensive", prefix)
		}
		for _, p := range c.validateScript() {
			add("%s: %s", prefix, p)
		}
		if c.Script.evidence.kind == evidenceRejects {
			if _, err := regexp.Compile(c.Script.evidence.pattern); err != nil {
				add("%s: AzureRejects pattern: %v", prefix, err)
			}
		}
		if len(s.versions()) == 0 {
			add("%s: the plugin is verified with no API version", prefix)
		}
		// The live suite runs the case against every verified version.
		for _, version := range s.versions() {
			at := prefix
			if len(s.versions()) > 1 {
				at = fmt.Sprintf("%s at API version %s", prefix, version)
			}
			cp := registry.Lookup(s.plugin.Type, version)
			if cp == nil {
				add("%s: the plugin does not cover API version %s", at, version)
				continue
			}
			infos := ruleInfos(cp)
			for _, id := range c.Rules {
				info, ok := infos[id]
				if !ok {
					add("%s: no rule has ID %q at API version %s", at, id, version)
					continue
				}
				if err := c.Script.spec().fits(info); err != nil {
					add("%s: rule %s: %v", at, id, err)
				}
				if covered[cp] == nil {
					covered[cp] = map[string]bool{}
				}
				covered[cp][id] = true
			}
			if c.Script.nullShowsDiff && !slices.ContainsFunc(c.Rules, func(id string) bool {
				info, ok := infos[id]
				return ok && explicitNullAt(s.requestBody(c.Script.to), info.Path)
			}) {
				add("%s: NullShowsDiff needs to set a rule's property to null", at)
			}
			if c.Offline == OnlineCase {
				if err := s.renders(c, version); err != nil {
					add("%s: %v", at, err)
				}
			}
			if err := s.replay(cp, version, c, nil); err != nil {
				add("%s: offline replay: %v", at, err)
			}
		}
	}
	for _, problem := range s.acceptsProblems() {
		add("%s", problem)
	}
	for _, problem := range s.nullProblems(registry) {
		add("%s", problem)
	}
	for _, problem := range s.sharedEvidenceProblems(registry) {
		add("%s", problem)
	}

	for _, cp := range registry.Plugins() {
		if !rangeVerified(cp) {
			continue
		}
		for _, info := range cp.RuleInfos() {
			if !covered[cp][info.ID] {
				add("rule %s (%s) at API versions %s has no case", info.ID, info.Summary, cp.Versions)
			}
		}
	}

	if s.Gating == nil {
		add("Gating is not set")
	} else {
		for _, p := range s.replayGating(registry) {
			add("gating: %s", p)
		}
	}

	if len(problems) == 0 {
		problems = append(problems, s.killProblems(registry)...)
	}
	return problems
}

// sameCompiled reports whether each compiled plugin of p is one of want, by
// what the plugin declares: its range, enforcement, verified version, rule
// IDs, effects, paths and summaries, and the paths it keeps remote values
// of. Go code, e.g. a Check function, is not compared.
func sameCompiled(p plugins.Plugin, want []*plugins.Plugin) error {
	r, err := plugins.NewRegistry(p)
	if err != nil {
		return err
	}
	got := r.Plugins()
	matched := 0
	for _, w := range want {
		if !strings.EqualFold(w.Type, p.Type) {
			continue
		}
		i := slices.IndexFunc(got, func(g *plugins.Plugin) bool { return g.Versions == w.Versions })
		if i < 0 {
			continue
		}
		matched++
		a, b := fingerprint(got[i]), fingerprint(w)
		if extra, missing := without(a, b), without(b, a); len(extra)+len(missing) != 0 {
			return fmt.Errorf("at API versions %s it has %q, and lacks %q of the catalog's", w.Versions, extra, missing)
		}
	}
	if matched != len(got) {
		return fmt.Errorf("it compiles to %d plugins, %d of them registered in the catalog", len(got), matched)
	}
	return nil
}

func fingerprint(p *plugins.Plugin) []string {
	lines := []string{fmt.Sprintf("previews %t, enforced %t, verified with %v, revision %s", p.Previews, p.Enforce, p.VerifiedVersions, p.Revision())}
	for _, info := range p.RuleInfos() {
		lines = append(lines, fmt.Sprintf("%s (%s) at %s: %s", info.ID, info.Effect, info.Path, info.Summary))
	}
	return lines
}

// without returns the lines of a that b lacks.
func without(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(line string) bool { return slices.Contains(b, line) })
}

// sharedEvidenceProblems reports the diagnostic cases that check two
// requirements of one group, as RequiredWhen declares: the same message and
// severity about different properties. Each can be broken alone, with the
// others' properties set, and Azure may answer each differently, so each
// needs its own case and evidence.
func (s Suite) sharedEvidenceProblems(registry *plugins.Registry) []string {
	cp := registry.Lookup(s.plugin.Type, s.version())
	if cp == nil {
		return nil
	}
	type group struct {
		message  string
		severity plugins.Severity
	}
	groups := map[string]group{}
	for _, r := range cp.Rules.Requirements {
		groups[r.RuleID()] = group{r.Message, r.Severity}
	}
	var problems []string
	for _, c := range s.Cases {
		if !c.Script.spec().diagnostic {
			continue
		}
		seen := map[group]string{}
		for _, id := range c.Rules {
			g, ok := groups[id]
			if !ok {
				continue
			}
			if other, ok := seen[g]; ok {
				problems = append(problems, fmt.Sprintf("case %q: rules %s and %s are one requirement of different properties: "+
					"give each its own case, with the others' properties set, and its own evidence", c.Name, other, id))
				break
			}
			seen[g] = id
		}
	}
	return problems
}

// acceptsProblems reports the cases whose AzureAccepts evidence cannot be
// the reason for their rules (see AzureAccepts).
func (s Suite) acceptsProblems() []string {
	var problems []string
	for _, c := range s.Cases {
		if c.Script.evidence.kind != evidenceAccepts {
			continue
		}
		if k := c.Script.spec(); k.diagnostic {
			if k.severity == plugins.Error {
				problems = append(problems, fmt.Sprintf("case %q: an error needs AzureRejects or AzureIgnores evidence: if Azure accepts the request, make the rule a warning", c.Name))
			}
			continue
		}
		for _, id := range c.Rules {
			if !slices.ContainsFunc(s.Cases, func(o Case) bool {
				kind := o.Script.evidence.kind
				return o.Offline == OnlineCase && (kind == evidenceRejects || kind == evidenceIgnores) && slices.Contains(o.Rules, id)
			}) {
				problems = append(problems, fmt.Sprintf("case %q: Azure accepts the request, and rule %s has no live case with AzureRejects or AzureIgnores evidence showing why it exists", c.Name, id))
			}
		}
	}
	return problems
}

// nullProblems reports the request rules of the verified compiled plugins
// that lack a live case setting their property, or omitting it, and a live
// case setting it to an explicit null, unless WithoutNullCase waives the
// latter; and the waivers that are not for such a rule, give no reason or
// are stale.
func (s Suite) nullProblems(registry *plugins.Registry) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	request := map[string]bool{}
	for _, cp := range registry.Plugins() {
		if !rangeVerified(cp) {
			continue
		}
		for _, info := range cp.RuleInfos() {
			if info.Effect != plugins.EffectRequest || request[info.ID] {
				continue
			}
			request[info.ID] = true
			var value, null bool
			for _, c := range s.Cases {
				if c.Offline != OnlineCase || !slices.Contains(c.Rules, info.ID) {
					continue
				}
				if explicitNullAt(s.requestBody(c.Script.to), info.Path) {
					null = true
				} else {
					value = true
				}
			}
			_, waived := s.WithoutNullCase[info.ID]
			switch {
			case !value:
				add("request rule %s has no live case that sets %s or omits it", info.ID, info.Path)
			case null && waived:
				add("WithoutNullCase waives the null case of rule %s, which has one; remove the waiver", info.ID)
			case !null && !waived:
				add("request rule %s has no live case that sets %s to an explicit null", info.ID, info.Path)
			}
		}
	}
	for _, id := range sortedKeys(s.WithoutNullCase) {
		switch {
		case !request[id]:
			add("WithoutNullCase waives rule %s, which is not a request rule of the plugin", id)
		case strings.TrimSpace(s.WithoutNullCase[id]) == "":
			add("WithoutNullCase waives rule %s without a reason", id)
		}
	}
	return problems
}

// rangeVerified reports whether a compiled plugin holds some version the
// plugin is verified with.
func rangeVerified(p *plugins.Plugin) bool {
	return holdsVerified(p, p.Versions)
}

// holdsVerified reports whether r holds a version p is verified with.
func holdsVerified(p *plugins.Plugin, r plugins.VersionRange) bool {
	return p.Enforce && slices.ContainsFunc(p.VerifiedVersions, r.Contains)
}

func ruleInfos(p *plugins.Plugin) map[string]plugins.RuleInfo {
	out := map[string]plugins.RuleInfo{}
	for _, info := range p.RuleInfos() {
		out[info.ID] = info
	}
	return out
}

// renders reports whether every step configuration of a live case renders:
// each body of the script, with the outputs of all its remote checks.
func (s Suite) renders(c Case, version string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the configuration does not render: %v", r)
		}
	}()
	d := offlineData()
	script := c.Script
	bodies := []M{script.from, script.through, script.to}
	for _, id := range sortedKeys(script.changed) {
		bodies = append(bodies, script.changed[id])
	}
	checks := slices.Concat(script.checks, script.throughChecks, script.evidence.checks)
	for _, body := range bodies {
		if body != nil {
			s.config(d, configuration{version: version, toggle: on(), body: body, name: s.resourceName(d, c), more: c.extra(d, checks)})
		}
	}
	return nil
}

// killProblems replays the cases against every mutant of the plugin. Every
// mutant must make some case fail: otherwise the part it removes is
// untested, or inert. An offline case must be the only case some mutant
// makes fail: otherwise a live case covers all it checks, and it adds
// nothing; an offline case of a CustomizeDiff rule is exempt, as the
// mutants cannot take Go code apart to remove the branch it checks. A
// KeepsInPlace case of a replace rule must fail for some mutant,
// e.g. the one without the Defaults entry or allowing transition the case is
// about, so the case is seen to depend on them; and the rule must also have
// a case that replaces or rejects a change.
func (s Suite) killProblems(registry *plugins.Registry) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	sole := map[string]bool{}
	keepKilled := map[string]bool{}
	for _, m := range s.mutants(registry) {
		killed := false
		for _, c := range s.Cases {
			if c.Offline != OnlineCase {
				continue
			}
			keep := c.Script.kind == keepsInPlace
			if !keep && killed {
				continue
			}
			if k, replayed := s.kills(m, c); k {
				killed = true
				keepKilled[c.Name] = keepKilled[c.Name] || (keep && replayed)
			}
		}
		if killed {
			continue
		}
		var killers []string
		for _, c := range s.Cases {
			if c.Offline == OnlineCase {
				continue
			}
			if k, _ := s.kills(m, c); k {
				killers = append(killers, c.Name)
			}
		}
		switch len(killers) {
		case 0:
			add("no case fails without %s", m.label)
		case 1:
			sole[killers[0]] = true
		}
	}
	custom := customRuleIDs(s.plugin)
	isCustom := func(id string) bool { return custom[id] }
	for _, c := range s.Cases {
		switch {
		case c.Offline != OnlineCase && !sole[c.Name] && !slices.ContainsFunc(c.Rules, isCustom):
			add("offline case %q (%s) is not the only case that fails for any mutant: a live case checks all it does; remove it", c.Name, c.Offline)
		case c.Offline == OnlineCase && c.Script.kind == keepsInPlace && !keepKilled[c.Name] && !slices.ContainsFunc(c.Rules, isCustom):
			add("KeepsInPlace case %q fails for no mutant: no Defaults entry or Transition of its rules keeps the change in place", c.Name)
		}
		if c.Script.kind != keepsInPlace {
			continue
		}
		for _, id := range c.Rules {
			if !slices.ContainsFunc(s.Cases, func(o Case) bool {
				return (o.Script.kind == replacesOnChange || o.Script.kind == rejectsChange) && slices.Contains(o.Rules, id)
			}) {
				add("KeepsInPlace case %q: rule %s has no ReplacesOnChange or RejectsChange case", c.Name, id)
			}
		}
	}
	return problems
}
