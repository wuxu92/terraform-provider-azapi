package plugins

import (
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"slices"
)

// VersionedRules are rules that hold only for the API versions in Versions,
// which must lie within the plugin's range.
type VersionedRules struct {
	Versions VersionRange
	Rules    Rules
}

// split returns the plugins NewRegistry registers for p: p itself when it has
// no Versioned rules, otherwise one plugin per piece of its range between the
// boundaries of the Versioned ranges, holding Rules plus every set that covers
// the piece. Pieces without rules are dropped, so no plugin covers them.
func (p Plugin) split() ([]Plugin, error) {
	if err := p.Versions.validate(); err != nil {
		return nil, err
	}
	for _, v := range p.VerifiedVersions {
		if !p.Covers(v) {
			return nil, fmt.Errorf("verified version %q is outside %s", v, p.Versions)
		}
	}
	if len(p.Versioned) == 0 {
		return []Plugin{p}, nil
	}
	bounds := []string{p.Versions.start(), p.Versions.end()}
	for _, v := range p.Versioned {
		if err := v.Versions.validate(); err != nil {
			return nil, fmt.Errorf("versioned rules: %w", err)
		}
		if v.Versions.start() < p.Versions.start() || v.Versions.end() > p.Versions.end() {
			return nil, fmt.Errorf("versioned rules %s are outside the plugin range", v.Versions)
		}
		bounds = append(bounds, v.Versions.start(), v.Versions.end())
	}
	slices.Sort(bounds)
	bounds = slices.Compact(bounds)

	var pieces []Plugin
	for i := 0; i+1 < len(bounds); i++ {
		piece := Plugin{Type: p.Type, Versions: VersionRange{From: bounds[i]}, Previews: p.Previews, Enforce: p.Enforce, Rules: p.Rules}
		if bounds[i+1] != openEnd {
			piece.Versions.Until = bounds[i+1]
		}
		for _, v := range p.Versioned {
			// Every piece lies inside or outside each Versioned range, because
			// the range boundaries are piece boundaries.
			if v.Versions.start() > piece.Versions.start() || v.Versions.end() < piece.Versions.end() {
				continue
			}
			rules, err := mergeRules(piece.Rules, v.Rules)
			if err != nil {
				return nil, fmt.Errorf("versions %s: %w", piece.Versions, err)
			}
			piece.Rules = rules
		}
		if reflect.ValueOf(piece.Rules).IsZero() {
			continue
		}
		for _, v := range p.VerifiedVersions {
			if piece.Versions.Contains(v) {
				piece.VerifiedVersions = append(piece.VerifiedVersions, v)
			}
		}
		// A piece no verified version falls in is advisory.
		piece.Enforce = piece.Enforce && len(piece.VerifiedVersions) != 0
		pieces = append(pieces, piece)
	}
	return pieces, nil
}

// mergeRules returns base plus add, modifying neither. Lists are appended,
// base first, and repeated paths are dropped; Validate checks for the same
// path are appended. Unsupported set by both, or a path that base and add both
// set in Deprecated, Defaults, Transitions, Equivalent or ListKeys, is an
// error, because one rule must own it. A rule ID both set is rejected when
// the piece compiles.
func mergeRules(base, add Rules) (Rules, error) {
	if base.Unsupported != "" && add.Unsupported != "" {
		return Rules{}, errors.New("unsupported is set by two rule sets")
	}
	out := Rules{
		Unsupported:      cmp.Or(base.Unsupported, add.Unsupported),
		Validate:         mergeChecks(base.Validate, add.Validate),
		ForceNew:         appendNew(base.ForceNew, add.ForceNew),
		Requirements:     concat(base.Requirements, add.Requirements),
		Retired:          concat(base.Retired, add.Retired),
		CustomizeDiff:    concat(base.CustomizeDiff, add.CustomizeDiff),
		RemotePaths:      appendNew(base.RemotePaths, add.RemotePaths),
		PreserveChildren: concat(base.PreserveChildren, add.PreserveChildren),
		OmitOnUpdate:     concat(base.OmitOnUpdate, add.OmitOnUpdate),
		ClearOnRemove:    concat(base.ClearOnRemove, add.ClearOnRemove),
		RequiredOnCreate: concat(base.RequiredOnCreate, add.RequiredOnCreate),
	}
	var err error
	if out.Deprecated, err = mergeOwned("deprecated", base.Deprecated, add.Deprecated); err != nil {
		return Rules{}, err
	}
	if out.Defaults, err = mergeOwned("defaults", base.Defaults, add.Defaults); err != nil {
		return Rules{}, err
	}
	if out.Transitions, err = mergeOwned("transitions", base.Transitions, add.Transitions); err != nil {
		return Rules{}, err
	}
	if out.Equivalent, err = mergeOwned("equivalent", base.Equivalent, add.Equivalent); err != nil {
		return Rules{}, err
	}
	if out.ListKeys, err = mergeOwned("list_keys", base.ListKeys, add.ListKeys); err != nil {
		return Rules{}, err
	}
	return out, nil
}

// concat returns a new slice holding a then b, or nil when both are empty.
func concat[T any](a, b []T) []T {
	if len(a)+len(b) == 0 {
		return nil
	}
	return append(append(make([]T, 0, len(a)+len(b)), a...), b...)
}

// appendNew is concat without the elements of b that are already present.
func appendNew(a, b []string) []string {
	out := concat(a, nil)
	for _, s := range b {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func mergeChecks(a, b map[string][]Check) map[string][]Check {
	if len(a)+len(b) == 0 {
		return nil
	}
	out := make(map[string][]Check, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = concat(out[k], v)
	}
	return out
}

func mergeOwned[V any](kind string, a, b map[string]V) (map[string]V, error) {
	if len(a)+len(b) == 0 {
		return nil, nil
	}
	out := make(map[string]V, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for _, k := range sortedKeys(b) {
		if _, set := out[k]; set {
			return nil, fmt.Errorf("%s path %q is set by more than one rule set", kind, k)
		}
		out[k] = b[k]
	}
	return out, nil
}
