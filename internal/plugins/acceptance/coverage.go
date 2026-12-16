package acceptance

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// RequireCoverage checks, without Azure, that suites cover declarations, the
// plugins of one service:
//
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
		version := s.version(c)
		cp := registry.Lookup(s.Plugin.Type, version)
		if cp == nil {
			add("%s: the plugin does not cover API version %s", prefix, version)
			continue
		}
		if !cp.Verified(version) {
			add("%s: the plugin is not verified with API version %s", prefix, version)
		}
		infos := ruleInfos(cp)
		for _, id := range c.Rules {
			info, ok := infos[id]
			if !ok {
				add("%s: no rule has ID %q at API version %s", prefix, id, version)
				continue
			}
			if err := c.Script.spec().fits(info); err != nil {
				add("%s: rule %s: %v", prefix, id, err)
			}
			if covered[cp] == nil {
				covered[cp] = map[string]bool{}
			}
			covered[cp][id] = true
		}
		if c.Offline == OnlineCase {
			if err := s.renders(c, version); err != nil {
				add("%s: %v", prefix, err)
			}
		}
		if c.Script.evidence.kind == evidenceRejects {
			if _, err := regexp.Compile(c.Script.evidence.pattern); err != nil {
				add("%s: AzureRejects pattern: %v", prefix, err)
			}
		}
		if err := s.replay(cp, version, c, nil); err != nil {
			add("%s: offline replay: %v", prefix, err)
		}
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

// rangeVerified reports whether a compiled plugin holds some version the
// plugin is verified with.
func rangeVerified(p *plugins.Plugin) bool {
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
			s.config(d, configuration{version: version, toggle: on(), body: body, name: s.resourceName(d, c), more: c.extra(d, c.Script.checks)})
		}
	}
	return nil
}

// killProblems replays the cases against every mutant of the plugin. Every
// mutant must make some case fail: otherwise the part it removes is
// untested, or inert. An offline case must be the only case some mutant
// makes fail: otherwise a live case covers all it checks, and it adds
// nothing. A KeepsInPlace case of a replace rule must fail for some mutant,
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
			if keep := c.Script.kind == keepsInPlace; (keep || !killed) && s.kills(m, c) {
				killed = true
				keepKilled[c.Name] = keepKilled[c.Name] || keep
			}
		}
		if killed {
			continue
		}
		var killers []string
		for _, c := range s.Cases {
			if c.Offline != OnlineCase && s.kills(m, c) {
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
	custom := customRuleIDs(s.Plugin)
	for _, c := range s.Cases {
		switch {
		case c.Offline != OnlineCase && !sole[c.Name]:
			add("offline case %q (%s) is not the only case that fails for any mutant: a live case checks all it does; remove it", c.Name, c.Offline)
		case c.Offline == OnlineCase && c.Script.kind == keepsInPlace && !keepKilled[c.Name] && !slices.ContainsFunc(c.Rules, func(id string) bool { return custom[id] }):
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
