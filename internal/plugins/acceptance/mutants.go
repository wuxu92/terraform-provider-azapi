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
	label  string
	plugin plugins.Plugin
	// removed is the ID of a rule the mutant drops: the replay keeps the
	// declaration and disables the rule, so the cases that name it still
	// compile. Removing one Requirement, ForceNew path, request rule
	// (PreserveChildren, ResendImmutable, OmitOnUpdate, ClearOnRemove,
	// RequiredOnCreate), Equivalent entry or CustomizeDiff rule is such a
	// mutant.
	removed string
}

// mutants returns the declaration mutants of the suite's plugin and one
// mutant without each rule of a verified compiled plugin.
func (s Suite) mutants(registry *plugins.Registry) []mutant {
	out := declarationMutants(s.Plugin)
	var seen []string
	for _, cp := range registry.Plugins() {
		if !rangeVerified(cp) {
			continue
		}
		for _, info := range cp.RuleInfos() {
			if !slices.Contains(seen, info.ID) {
				seen = append(seen, info.ID)
				out = append(out, mutant{label: "rule " + info.ID, plugin: s.Plugin, removed: info.ID})
			}
		}
	}
	return out
}

// kills reports whether case c fails against m. A mutant the registry
// rejects cannot ship, and one that no longer covers the case's version
// leaves it untested: both count as killed. Otherwise the case must fail when
// replayed against the mutant; a mutant that drops a rule the case names
// fails it only if the case sees the rule's effect go.
func (s Suite) kills(m mutant, c Case) bool {
	registry, err := plugins.NewRegistry(m.plugin)
	if err != nil {
		return true
	}
	version := s.version(c)
	cp := registry.Lookup(s.Plugin.Type, version)
	if cp == nil {
		return true
	}
	ms := s
	ms.Plugin = m.plugin
	var removed []string
	if m.removed != "" {
		removed = []string{m.removed}
	}
	return ms.replay(cp, version, c, removed) != nil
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
// value, Defaults entry and Versioned set removed in turn, also inside each
// Versioned set. A Versioned set whose range holds no version the plugin is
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
