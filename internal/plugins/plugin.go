// Package plugins attaches curated, per-ARM-type knowledge to azapi_resource:
// plan-time validation, replacement decisions, plan-time checks over prior and
// planned values, and request shaping before a PUT.
//
// A plugin declares rules for one ARM resource type over a range of API
// versions. Rules address values by ARM JSON path and run on plain JSON
// documents (map[string]any); they never see Terraform framework types, so each
// rule is testable as a pure function. The azapi_resource adapter in
// internal/services owns the mapping between Terraform values and documents.
package plugins

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Plugin holds the rules for one ARM resource type over an API-version range.
type Plugin struct {
	// Type is the ARM resource type, e.g. "Microsoft.KeyVault/vaults". Lookups
	// match it case-insensitively.
	Type string
	// Versions selects the API versions the rules hold for.
	Versions VersionRange
	// Enforce reports findings as errors and plans replacement. When false, both
	// surface as warnings only, so rules can ship before acceptance evidence
	// exists for the type. BeforePut runs in both modes.
	Enforce bool
	Rules   Rules

	// Compiled by NewRegistry.
	validate    []validateRule
	forceNew    []path
	transitions []transitionRule
}

// Rules is the knowledge a plugin carries. Every path, including the paths
// conditions and message placeholders read, is an ARM JSON path (see path.go)
// and must resolve in the bicep definition of every API version in the
// plugin's range; the catalog test enforces this. Paths inside CustomizeDiff
// and BeforePut are not checked.
type Rules struct {
	// Validate maps a path to checks applied to every known, non-null value at
	// that path.
	Validate map[string][]Check
	// ForceNew lists paths whose planned change requires replacing the resource.
	// Array markers are not allowed.
	ForceNew []string
	// Requirements are property combinations the API refuses whatever the prior
	// state, checked in order against the planned document on create and update.
	Requirements []Requirement
	// Transitions maps the path of a string property to the ordered rules for
	// how its value may change, checked on create and update. Array markers are
	// not allowed.
	Transitions map[string][]Transition
	// CustomizeDiff decides plan-time outcomes that depend on prior and planned
	// values together and that Requirements and Transitions cannot express.
	CustomizeDiff func(Diff) DiffResult
	// BeforePut adjusts the request body right before azapi_resource sends it.
	BeforePut func(*Put)
}

type validateRule struct {
	raw    string
	path   path
	checks []Check
}

func (p *Plugin) compile() error {
	if p.Type == "" {
		return fmt.Errorf("type is empty")
	}
	if err := p.Versions.validate(); err != nil {
		return err
	}
	raws := sortedKeys(p.Rules.Validate)
	p.validate = make([]validateRule, 0, len(raws))
	for _, raw := range raws {
		checks := p.Rules.Validate[raw]
		if len(checks) == 0 {
			return fmt.Errorf("validate path %q has no checks", raw)
		}
		parsed, err := parsePath(raw)
		if err != nil {
			return fmt.Errorf("validate: %w", err)
		}
		p.validate = append(p.validate, validateRule{raw: raw, path: parsed, checks: checks})
	}
	p.forceNew = make([]path, 0, len(p.Rules.ForceNew))
	for _, raw := range p.Rules.ForceNew {
		parsed, err := parsePath(raw)
		if err != nil {
			return fmt.Errorf("force_new: %w", err)
		}
		if parsed.hasEach() {
			return fmt.Errorf("force_new path %q must not contain []", raw)
		}
		p.forceNew = append(p.forceNew, parsed)
	}
	for i, r := range p.Rules.Requirements {
		if err := r.validate(); err != nil {
			return fmt.Errorf("requirement %d (%s): %w", i, r.Path, err)
		}
	}
	raws = sortedKeys(p.Rules.Transitions)
	p.transitions = make([]transitionRule, 0, len(raws))
	for _, raw := range raws {
		transitions := p.Rules.Transitions[raw]
		if len(transitions) == 0 {
			return fmt.Errorf("transitions path %q has no transitions", raw)
		}
		parsed, err := parsePath(raw)
		if err != nil {
			return fmt.Errorf("transitions: %w", err)
		}
		if parsed.hasEach() {
			return fmt.Errorf("transitions path %q must not contain []", raw)
		}
		for i, t := range transitions {
			if err := t.validate(); err != nil {
				return fmt.Errorf("transition %d of %q: %w", i, raw, err)
			}
		}
		p.transitions = append(p.transitions, transitionRule{raw: raw, path: parsed, transitions: transitions})
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// VersionRange selects API versions by date. From is inclusive; Until is
// exclusive, and an empty Until keeps the range open for versions added to the
// embedded index later. A preview version belongs to the range its date falls in.
type VersionRange struct {
	From  string
	Until string
}

// From returns an open-ended range starting at version.
func From(version string) VersionRange {
	return VersionRange{From: version}
}

// Contains reports whether apiVersion falls inside the range.
func (r VersionRange) Contains(apiVersion string) bool {
	date, ok := versionDate(apiVersion)
	if !ok {
		return false
	}
	from, _ := versionDate(r.From)
	if date < from {
		return false
	}
	until, bounded := versionDate(r.Until)
	return !bounded || date < until
}

func (r VersionRange) String() string {
	until := r.Until
	if until == "" {
		until = "open"
	}
	return fmt.Sprintf("[%s, %s)", r.From, until)
}

func (r VersionRange) validate() error {
	from, ok := versionDate(r.From)
	if !ok {
		return fmt.Errorf("version range %s: From must start with a YYYY-MM-DD date", r)
	}
	if r.Until == "" {
		return nil
	}
	until, ok := versionDate(r.Until)
	if !ok {
		return fmt.Errorf("version range %s: Until must start with a YYYY-MM-DD date", r)
	}
	if until <= from {
		return fmt.Errorf("version range %s is empty", r)
	}
	return nil
}

func (r VersionRange) overlaps(other VersionRange) bool {
	return r.start() < other.end() && other.start() < r.end()
}

func (r VersionRange) start() string {
	date, _ := versionDate(r.From)
	return date
}

func (r VersionRange) end() string {
	if date, ok := versionDate(r.Until); ok {
		return date
	}
	return "9999-99-99"
}

var versionDatePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}`)

func versionDate(version string) (string, bool) {
	if !versionDatePattern.MatchString(version) {
		return "", false
	}
	return version[:10], true
}

// Registry indexes plugins by ARM type for lookup by type and API version.
type Registry struct {
	byType map[string][]*Plugin
}

// NewRegistry compiles plugins. It rejects malformed rules and overlapping
// version ranges for the same type, so a lookup never has two answers.
func NewRegistry(plugins ...Plugin) (*Registry, error) {
	r := &Registry{byType: make(map[string][]*Plugin, len(plugins))}
	for i := range plugins {
		p := plugins[i]
		if err := p.compile(); err != nil {
			return nil, fmt.Errorf("plugin %s %s: %w", p.Type, p.Versions, err)
		}
		key := strings.ToLower(p.Type)
		for _, other := range r.byType[key] {
			if other.Versions.overlaps(p.Versions) {
				return nil, fmt.Errorf("plugin %s: version range %s overlaps %s", p.Type, p.Versions, other.Versions)
			}
		}
		r.byType[key] = append(r.byType[key], &p)
	}
	return r, nil
}

// MustNewRegistry is NewRegistry for the built-in catalog; it panics on error.
func MustNewRegistry(plugins ...Plugin) *Registry {
	r, err := NewRegistry(plugins...)
	if err != nil {
		panic(err)
	}
	return r
}

// Lookup returns the plugin for an ARM type and API version, or nil.
func (r *Registry) Lookup(resourceType, apiVersion string) *Plugin {
	for _, p := range r.byType[strings.ToLower(resourceType)] {
		if p.Versions.Contains(apiVersion) {
			return p
		}
	}
	return nil
}

// Plugins returns every registered plugin ordered by type, then range start.
func (r *Registry) Plugins() []*Plugin {
	out := make([]*Plugin, 0, len(r.byType))
	for _, ps := range r.byType {
		out = append(out, ps...)
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := strings.ToLower(out[i].Type), strings.ToLower(out[j].Type); a != b {
			return a < b
		}
		return out[i].Versions.start() < out[j].Versions.start()
	})
	return out
}
