// Package plugins attaches curated, per-ARM-type knowledge to azapi_resource:
// plan-time validation, replacement decisions, plan-time checks over prior,
// planned and remote values, request shaping before a PUT, and drift
// equivalence when reading the resource.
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
	"slices"
	"sort"
	"strings"
)

// Plugin holds the rules for one ARM resource type over an API-version range.
type Plugin struct {
	// Type is the ARM resource type, e.g. "Microsoft.KeyVault/vaults". Lookups
	// match it case-insensitively.
	Type string
	// Versions selects the API versions the plugin covers. Rules hold for all
	// of them.
	Versions VersionRange
	// Enforce reports Error findings as errors. When false they surface as
	// warnings, so validation rules can ship before acceptance evidence
	// exists for the type. Warning findings, replacement, request shaping and
	// drift equivalence apply in both modes.
	Enforce bool
	Rules   Rules
	// Versioned lists rules that hold for part of Versions only, e.g. for a
	// property added in a later API version, or a behavior that ended. The
	// rules for an API version are Rules plus every set whose range contains
	// it. NewRegistry splits the plugin at the boundaries of these ranges.
	Versioned []VersionedRules

	// Compiled by NewRegistry.
	validate    []validateRule
	forceNew    []path
	transitions []transitionRule
	retired     []retirementRule
	remote      []path
	putDefaults []putDefault
	keepRemote  []path
	createOnly  []path
	strip       []stripRule
	equivalent  map[string]Equivalence
	listKeys    map[string]string
	refs        []rulePath
}

// Rules is the knowledge a plugin carries. Every path, including the paths
// conditions and message placeholders read, is an ARM JSON path (see path.go)
// and must resolve in the bicep definition of every API version the rules
// apply to; the catalog test enforces this. Paths inside CustomizeDiff
// and BeforePut are not checked.
type Rules struct {
	// Unsupported, when set, is reported at `type` in every plan of the type:
	// azapi_resource cannot manage it, e.g. because the API has no GET for it.
	// The message reads as a predicate on the type and names the resource to
	// use instead.
	Unsupported string
	// Validate maps a path to checks applied to every known, non-null value at
	// that path.
	Validate map[string][]Check
	// Deprecated maps a path to a message reported as a warning for every
	// known, non-null value at that path.
	Deprecated map[string]string
	// Defaults maps a path to the value Azure assumes when the property is
	// omitted. Value conditions read it for a property that the planned,
	// remote and prior documents all lack, and ForceNew compares with it when
	// the prior and remote documents lack the property. Array markers are not
	// allowed.
	Defaults map[string]any
	// ForceNew lists paths whose planned change requires replacing the
	// resource. Their remote values are kept like RemotePaths. Array markers
	// are not allowed.
	ForceNew []string
	// Requirements are property combinations the API refuses whatever the
	// prior state, checked in order against the planned document.
	Requirements []Requirement
	// Transitions maps the path of a property to the ordered rules for how its
	// value may change, checked on create and update. Array markers are not
	// allowed.
	Transitions map[string][]Transition
	// Retired lists values Azure no longer accepts: an error when the plan
	// introduces one, a warning when the resource already has it.
	Retired []Retirement
	// CustomizeDiff decides plan-time outcomes that the declarative rules
	// cannot express.
	CustomizeDiff func(Diff) DiffResult
	// RemotePaths lists the paths whose remote values azapi_resource keeps
	// from the last read for plan time, as Diff.Remote. Array markers are not
	// allowed.
	RemotePaths []string
	// PutDefaults send properties the API requires in every request when the
	// request omits them, in order. Array markers are not allowed.
	PutDefaults []PutDefault
	// KeepRemote lists paths an update request copies from the remote
	// resource when the request has the parent object but omits the property.
	// Array markers are not allowed.
	KeepRemote []string
	// CreateOnly lists paths an update request omits: properties the API
	// applies only when it creates the resource. Array markers are not
	// allowed.
	CreateOnly []string
	// Strip deletes properties from the request when their condition holds
	// for it.
	Strip []StripRule
	// BeforePut adjusts the request body after the declarative request rules.
	BeforePut func(*Put)
	// Equivalent maps a path to the Equivalence that decides whether a remote
	// value differs from the configured value only in how it is written.
	Equivalent map[string]Equivalence
	// ListKeys maps the path of an array of objects to the comma-separated
	// keys identifying its elements, the default list_unique_id_property.
	ListKeys map[string]string
}

type validateRule struct {
	raw      string
	path     path
	checks   []Check
	severity Severity
	// known is set when a check is KnownValues.
	known bool
}

// rulePath is a path a rule reads, for the resolve gate.
type rulePath struct {
	kind string
	raw  string
}

type putDefault struct {
	path path
	PutDefault
}

type stripRule struct {
	path path
	StripRule
}

func (p *Plugin) compile() error {
	if p.Type == "" {
		return fmt.Errorf("type is empty")
	}
	if err := p.Versions.validate(); err != nil {
		return err
	}
	r := p.Rules
	p.refs = nil
	// ref parses a path a rule reads and records it for the resolve gate.
	ref := func(kind, raw string, each bool) (path, error) {
		parse := parseFlatPath
		if each {
			parse = parsePath
		}
		parsed, err := parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", kind, err)
		}
		p.refs = append(p.refs, rulePath{kind: kind, raw: raw})
		return parsed, nil
	}
	// flatRefs is ref for paths without array markers.
	flatRefs := func(kind string, raws ...string) ([]path, error) {
		out := make([]path, len(raws))
		for i, raw := range raws {
			parsed, err := ref(kind, raw, false)
			if err != nil {
				return nil, err
			}
			out[i] = parsed
		}
		return out, nil
	}
	// conditionalRef is ref for the path of a request rule and the paths its
	// condition reads.
	conditionalRef := func(kind, raw string, when Condition) (path, error) {
		if _, err := flatRefs(kind, when.paths...); err != nil {
			return nil, err
		}
		return ref(kind, raw, false)
	}
	// flatKey returns raw without array markers, the key Equivalent and
	// ListKeys are looked up by, and fails when another raw path has it.
	flatKey := func(kind, raw string, seen map[string]string) (string, error) {
		key := strings.ReplaceAll(raw, "[]", "")
		if other, dup := seen[key]; dup {
			return "", fmt.Errorf("%s paths %q and %q both address %q", kind, other, raw, key)
		}
		seen[key] = raw
		return key, nil
	}
	var err error

	p.validate = nil
	for _, raw := range sortedKeys(r.Validate) {
		checks := r.Validate[raw]
		if len(checks) == 0 {
			return fmt.Errorf("validate path %q has no checks", raw)
		}
		parsed, err := ref("validate", raw, true)
		if err != nil {
			return err
		}
		rule := validateRule{raw: raw, path: parsed, checks: checks}
		for _, check := range checks {
			if _, ok := check.(knownValues); ok {
				rule.known = true
			}
			if nestsKnownValues(check) {
				return fmt.Errorf("validate path %q: KnownValues must be a direct check, not inside All or Any", raw)
			}
			if rel, ok := check.(interface{ relativePaths() []string }); ok {
				for _, key := range rel.relativePaths() {
					if _, err := ref("validate", raw+"[]."+key, true); err != nil {
						return err
					}
				}
			}
		}
		p.validate = append(p.validate, rule)
	}
	for _, raw := range sortedKeys(r.Deprecated) {
		if r.Deprecated[raw] == "" {
			return fmt.Errorf("deprecated path %q has no message", raw)
		}
		parsed, err := ref("deprecated", raw, true)
		if err != nil {
			return err
		}
		p.validate = append(p.validate, validateRule{raw: raw, path: parsed, checks: []Check{deprecation(r.Deprecated[raw])}, severity: Warning})
	}
	for _, raw := range sortedKeys(r.Defaults) {
		if r.Defaults[raw] == nil {
			return fmt.Errorf("defaults path %q has no value", raw)
		}
	}
	if _, err := flatRefs("defaults", sortedKeys(r.Defaults)...); err != nil {
		return err
	}
	if p.forceNew, err = flatRefs("force_new", r.ForceNew...); err != nil {
		return err
	}
	for i, req := range r.Requirements {
		if err := req.validate(); err != nil {
			return fmt.Errorf("requirement %d (%s): %w", i, req.Path, err)
		}
		// validate has parsed every path; record them for the resolve gate.
		for _, raw := range req.gatePaths() {
			p.refs = append(p.refs, rulePath{kind: "requirement", raw: raw})
		}
	}
	p.transitions = nil
	for _, raw := range sortedKeys(r.Transitions) {
		transitions := r.Transitions[raw]
		if len(transitions) == 0 {
			return fmt.Errorf("transitions path %q has no transitions", raw)
		}
		parsed, err := ref("transitions", raw, false)
		if err != nil {
			return err
		}
		for i, t := range transitions {
			if err := t.validate(); err != nil {
				return fmt.Errorf("transition %d of %q: %w", i, raw, err)
			}
		}
		p.transitions = append(p.transitions, transitionRule{raw: raw, path: parsed, transitions: transitions})
	}
	p.retired = nil
	for i, ret := range r.Retired {
		if err := ret.validate(); err != nil {
			return fmt.Errorf("retirement %d (%s): %w", i, ret.Path, err)
		}
		parsed, err := ref("retired", ret.Path, false)
		if err != nil {
			return err
		}
		p.retired = append(p.retired, retirementRule{path: parsed, Retirement: ret})
	}
	if p.remote, err = flatRefs("remote_paths", r.RemotePaths...); err != nil {
		return err
	}
	// ForceNew reads the remote value when the prior state lacks the
	// property, so its paths are kept with the remote values too.
	for i, raw := range r.ForceNew {
		if !slices.Contains(r.RemotePaths, raw) {
			p.remote = append(p.remote, p.forceNew[i])
		}
	}
	p.putDefaults = make([]putDefault, len(r.PutDefaults))
	for i, d := range r.PutDefaults {
		if d.Value == nil {
			return fmt.Errorf("put_defaults path %q has no value", d.Path)
		}
		parsed, err := conditionalRef("put_defaults", d.Path, d.When)
		if err != nil {
			return err
		}
		p.putDefaults[i] = putDefault{path: parsed, PutDefault: d}
	}
	if p.keepRemote, err = flatRefs("keep_remote", r.KeepRemote...); err != nil {
		return err
	}
	if p.createOnly, err = flatRefs("create_only", r.CreateOnly...); err != nil {
		return err
	}
	p.strip = make([]stripRule, len(r.Strip))
	for i, s := range r.Strip {
		parsed, err := conditionalRef("strip", s.Path, s.When)
		if err != nil {
			return err
		}
		p.strip[i] = stripRule{path: parsed, StripRule: s}
	}
	p.equivalent = make(map[string]Equivalence, len(r.Equivalent))
	seen := make(map[string]string, len(r.Equivalent))
	for _, raw := range sortedKeys(r.Equivalent) {
		if r.Equivalent[raw] == nil {
			return fmt.Errorf("equivalent path %q has no equivalence", raw)
		}
		if _, err := ref("equivalent", raw, true); err != nil {
			return err
		}
		key, err := flatKey("equivalent", raw, seen)
		if err != nil {
			return err
		}
		p.equivalent[key] = r.Equivalent[raw]
	}
	p.listKeys = make(map[string]string, len(r.ListKeys))
	seen = make(map[string]string, len(r.ListKeys))
	for _, raw := range sortedKeys(r.ListKeys) {
		if _, err := ref("list_keys", raw+"[]", true); err != nil {
			return err
		}
		for _, key := range strings.Split(r.ListKeys[raw], ",") {
			if _, err := ref("list_keys", raw+"[]."+strings.TrimSpace(key), true); err != nil {
				return err
			}
		}
		key, err := flatKey("list_keys", raw, seen)
		if err != nil {
			return err
		}
		p.listKeys[key] = r.ListKeys[raw]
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
	return openEnd
}

// openEnd is the end of a range without Until; it sorts after every date.
const openEnd = "9999-99-99"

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
// version ranges for the same type, so a lookup never has two answers. A
// plugin with Versioned rules is registered as one plugin per piece of its
// range, each holding the rules that apply there.
func NewRegistry(plugins ...Plugin) (*Registry, error) {
	r := &Registry{byType: make(map[string][]*Plugin, len(plugins))}
	declared := make(map[string][]VersionRange, len(plugins))
	for _, p := range plugins {
		pieces, err := p.split()
		if err != nil {
			return nil, fmt.Errorf("plugin %s %s: %w", p.Type, p.Versions, err)
		}
		key := strings.ToLower(p.Type)
		for _, other := range declared[key] {
			if other.overlaps(p.Versions) {
				return nil, fmt.Errorf("plugin %s: version range %s overlaps %s", p.Type, p.Versions, other)
			}
		}
		declared[key] = append(declared[key], p.Versions)
		for i := range pieces {
			piece := &pieces[i]
			if err := piece.compile(); err != nil {
				return nil, fmt.Errorf("plugin %s %s: %w", piece.Type, piece.Versions, err)
			}
			r.byType[key] = append(r.byType[key], piece)
		}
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
