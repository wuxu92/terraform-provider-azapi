package acceptance

import (
	"fmt"
	"slices"
	"sort"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// mutant is the plugin with one part of its rules removed: a part of the
// declaration, or a whole rule.
type mutant struct {
	label    string
	plugin   plugins.Plugin
	registry *plugins.Registry
	// removed is the ID of a rule the mutant drops: the replay keeps the
	// declaration and disables the rule, so the cases that name it still
	// compile. Removing one Requirement, ForceNew path, request rule
	// (PreserveChildren, ResendImmutable, OmitOnUpdate, ClearOnRemove,
	// RequiredOnCreate), Equivalent entry or CustomizeDiff rule is such a
	// mutant.
	removed string
}

// mutants returns the declaration mutants of the suite's plugin and one
// mutant without each rule of a verified compiled plugin. A declaration
// mutant the registry rejects cannot ship, so no case needs to fail for it:
// it is left out.
func (s Suite) mutants(registry *plugins.Registry) []mutant {
	var out []mutant
	for _, m := range declarationMutants(s.plugin) {
		r, err := plugins.NewRegistry(m.plugin)
		if err != nil {
			continue
		}
		m.registry = r
		out = append(out, m)
	}
	var seen []string
	for _, cp := range registry.Plugins() {
		if !rangeVerified(cp) {
			continue
		}
		for _, info := range cp.RuleInfos() {
			if !slices.Contains(seen, info.ID) {
				seen = append(seen, info.ID)
				out = append(out, mutant{label: "rule " + info.ID, plugin: s.plugin, registry: registry, removed: info.ID})
			}
		}
	}
	return out
}

// kills reports whether case c fails against m, and whether it was replayed
// to tell. A mutant that no longer covers the case's version leaves it
// untested, which counts as killed without a replay. Otherwise the case must
// fail when replayed against the mutant; a mutant that drops a rule the case
// names fails it only if the case sees the rule's effect go.
func (s Suite) kills(m mutant, c Case) (killed, replayed bool) {
	version := s.version()
	cp := m.registry.Lookup(s.plugin.Type, version)
	if cp == nil {
		return true, false
	}
	ms := s
	ms.plugin = m.plugin
	var removed []string
	if m.removed != "" {
		removed = []string{m.removed}
	}
	return ms.replay(cp, version, c, removed) != nil, true
}

// customRuleIDs are the IDs of the CustomizeDiff rules of p: Go code the
// declaration mutants cannot take apart.
func customRuleIDs(p plugins.Plugin) map[string]bool {
	out := map[string]bool{}
	add := func(r plugins.Rules) {
		for _, c := range r.CustomizeDiff {
			out[c.ID] = true
		}
	}
	add(p.Rules)
	for _, v := range p.Versioned {
		add(v.Rules)
	}
	return out
}

// declarationMutants returns p with each Validate check, Transition, Retired
// value, Defaults entry and Versioned set removed in turn, and with each
// severity, Transition outcome between Reject and Warn, and SendChanges
// flipped in turn, also inside each Versioned set. A Versioned set whose range holds no version the plugin is
// verified with has no mutants: no case runs there.
func declarationMutants(p plugins.Plugin) []mutant {
	var out []mutant
	for _, rm := range ruleMutants(p.Rules) {
		m := p
		m.Rules = rm.rules
		out = append(out, mutant{label: rm.label, plugin: m})
	}
	for i, v := range p.Versioned {
		if !holdsVerified(&p, v.Versions) {
			continue
		}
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
		for i, check := range r.Validate[at] {
			m := r
			m.Validate = withoutElement(r.Validate, at, i)
			out = append(out, rulesMutant{label: fmt.Sprintf("check %d of rule %s", i+1, plugins.KindValidate.ID(at)), rules: m})
			flipped, isWarning := plugins.WarningCheck(check)
			if !isWarning {
				flipped = plugins.AsWarning(check)
			}
			m.Validate = withElement(r.Validate, at, i, flipped)
			out = append(out, rulesMutant{label: fmt.Sprintf("check %d of rule %s with its severity flipped", i+1, plugins.KindValidate.ID(at)), rules: m})
		}
	}
	for _, at := range sortedKeys(r.Transitions) {
		for i, t := range r.Transitions[at] {
			m := r
			m.Transitions = withoutElement(r.Transitions, at, i)
			out = append(out, rulesMutant{label: fmt.Sprintf("transition %d of rule %s", i+1, plugins.KindTransition.ID(at)), rules: m})
			switch t.Outcome {
			case plugins.Reject:
				t.Outcome = plugins.Warn
			case plugins.Warn:
				t.Outcome = plugins.Reject
			default:
				continue
			}
			m.Transitions = withElement(r.Transitions, at, i, t)
			out = append(out, rulesMutant{label: fmt.Sprintf("transition %d of rule %s with Reject and Warn swapped", i+1, plugins.KindTransition.ID(at)), rules: m})
		}
	}
	for i := range r.Requirements {
		m := r
		m.Requirements = slices.Clone(r.Requirements)
		m.Requirements[i].Severity = flipSeverity(m.Requirements[i].Severity)
		out = append(out, rulesMutant{label: fmt.Sprintf("rule %s with its severity flipped", r.Requirements[i].RuleID()), rules: m})
	}
	for i, ret := range r.Retired {
		m := r
		m.Retired = slices.Clone(r.Retired)
		m.Retired[i].Severity = flipSeverity(ret.Severity)
		out = append(out, rulesMutant{label: fmt.Sprintf("rule %s with its severity flipped", plugins.KindRetired.ID(ret.Path)), rules: m})
	}
	for i, rule := range r.OmitOnUpdate {
		m := r
		m.OmitOnUpdate = slices.Clone(r.OmitOnUpdate)
		m.OmitOnUpdate[i].SendChanges = !rule.SendChanges
		out = append(out, rulesMutant{label: fmt.Sprintf("rule %s with SendChanges flipped", plugins.KindOmitOnUpdate.ID(rule.Path)), rules: m})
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
			out = append(out, rulesMutant{label: fmt.Sprintf("retired value %s of rule %s", v, plugins.KindRetired.ID(ret.Path)), rules: m})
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
		// Defaults are no rule, so the label names the path.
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

// withElement returns a copy of m with element i of m[key] replaced by v.
func withElement[V any](m map[string][]V, key string, i int, v V) map[string][]V {
	out := make(map[string][]V, len(m))
	for k, e := range m {
		out[k] = e
	}
	out[key] = slices.Clone(m[key])
	out[key][i] = v
	return out
}

func flipSeverity(s plugins.Severity) plugins.Severity {
	if s == plugins.Warning {
		return plugins.Error
	}
	return plugins.Warning
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
