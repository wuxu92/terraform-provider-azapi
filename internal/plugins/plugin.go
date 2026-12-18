// Package plugins attaches curated, per-ARM-type knowledge to azapi_resource:
// plan-time validation, replacement decisions, plan-time checks over prior,
// planned and remote values, request adjustments before a PUT, and drift
// equivalence when reading the resource.
//
// A plugin declares rules for one ARM resource type over a range of API
// versions. Rules address values by ARM JSON path and run on plain JSON
// documents (map[string]any); they never see Terraform framework types, so each
// rule is testable as a pure function. The azapi_resource adapter in
// internal/services owns the mapping between Terraform values and documents,
// and Policy and Activate decide which rule effects apply to a resource.
package plugins

import (
	"fmt"
	"hash/fnv"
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
	// Previews includes the prerelease API versions in Versions, e.g.
	// 2024-01-01-preview. Without it, the plugin covers stable versions only.
	Previews bool
	// Enforce marks a verified plugin: the API behavior its rules predict was
	// confirmed live with each of VerifiedVersions. Only an enforced plugin
	// reports Error findings as errors, and only for a verified version and a
	// type the provider policy enforces; only an enforced plugin's
	// replacement, request and drift rules can take effect (see Activate).
	Enforce bool
	// VerifiedVersions lists the API versions the acceptance suite runs the
	// rules against. Required with Enforce; for the other versions in
	// Versions the plugin is advisory.
	VerifiedVersions []string
	Rules            Rules
	// Versioned lists rules that hold for part of Versions only, e.g. for a
	// property added in a later API version, or a behavior that ended. The
	// rules for an API version are Rules plus every set whose range contains
	// it. NewRegistry splits the plugin at the boundaries of these ranges.
	Versioned []VersionedRules

	// Compiled by NewRegistry.
	validate         []validateRule
	forceNew         []path
	transitions      []transitionRule
	retired          []retirementRule
	remote           []path
	preserveChildren []requestRule
	omitOnUpdate     []requestRule
	clearOnRemove    []requestRule
	requiredOnCreate []requiredRule
	equivalent       map[string]equivalentRule
	listKeys         map[string]string
	listKeyIDs       map[string]string
	refs             []rulePath
	infos            []RuleInfo
	revision         string
}

// Rules is the knowledge a plugin carries. Every path, including the paths
// conditions and message placeholders read, is an ARM JSON path (see path.go)
// and must resolve in the bicep definition of every API version the rules
// apply to; the catalog test enforces this. Paths inside CustomizeDiff are not
// checked.
type Rules struct {
	// Unsupported, when set, is reported at `type` in every plan of the type:
	// azapi_resource cannot manage it, e.g. because the API has no GET for it.
	// The message reads as a predicate on the type and names the resource to
	// use instead.
	Unsupported string
	// Validate maps a path to checks applied to every known, non-null value at
	// that path. A failing check is an error, except KnownValues and checks
	// wrapped in AsWarning, which report warnings.
	Validate map[string][]Check
	// Deprecated maps a path to a message reported as a warning for every
	// known, non-null value at that path.
	Deprecated map[string]string
	// Defaults maps a path to the value Azure assumes when the property is
	// omitted: the value Azure has when the remote values lack the property
	// (see Diff). Array markers are not allowed.
	Defaults map[string]any
	// ForceNew lists paths whose planned change requires replacing the
	// resource. Array markers are not allowed.
	ForceNew []string
	// Requirements are property combinations the API refuses whatever the
	// prior state, checked in order against the planned document.
	Requirements []Requirement
	// Transitions maps the path of a property to the ordered rules for how its
	// value may change, checked on create and update. Array markers are not
	// allowed. The Reject and Warn outcomes of a path are the diagnostics rule
	// "transition:<path>"; its Replace outcomes are the replace rule
	// "transition:<path>:replace". A matching outcome whose rule does not run
	// still ends the evaluation of the path.
	Transitions map[string][]Transition
	// Retired lists values Azure no longer accepts, or still accepts but
	// advises against: an error when the plan introduces one, a warning when
	// the resource already has it or the retirement's Severity is Warning.
	Retired []Retirement
	// CustomizeDiff decides plan-time outcomes that the declarative rules
	// cannot express.
	CustomizeDiff []CustomRule
	// RemotePaths lists more paths whose remote values azapi_resource keeps
	// from the last read for Diff.Remote, for CustomizeDiff. The paths the
	// declarative rules read are kept without being listed. Array markers are
	// not allowed.
	RemotePaths []string
	// PreserveChildren lists properties an update request copies from Azure
	// when it omits them, e.g. child resources the API deletes when a PUT
	// omits them. Missing objects on the way are created, and only writable
	// properties are copied. Array markers are not allowed.
	PreserveChildren []RequestRule
	// OmitOnUpdate lists properties an update request omits: the API applies
	// them only when it creates the resource and mishandles them on update.
	// With SendChanges, only a value that is the same as Azure's is omitted.
	// The configured value stays in the plan and state. Array markers are not
	// allowed.
	OmitOnUpdate []RequestRule
	// ClearOnRemove lists properties an update keeps when the request omits
	// them, so removing one from the configuration sends null to clear it.
	// Only a value the configuration set is cleared (see OwnedPaths). Array
	// markers are not allowed.
	ClearOnRemove []RequestRule
	// RequiredOnCreate lists properties a create request must carry although
	// the API definition marks them optional. Array markers are not allowed.
	RequiredOnCreate []RequiredValue
	// Equivalent maps a path to the Equivalence that decides whether a remote
	// value differs from the configured value only in how it is written.
	Equivalent map[string]Equivalence
	// ListKeys maps the path of an array of objects to the comma-separated
	// keys identifying its elements, the default list_unique_id_property.
	ListKeys map[string]string
}

// CustomRule is a plan-time rule in Go, for outcomes the declarative rules
// cannot express. Check returns Findings for plans the API will reject, and
// Replace for changes it cannot apply in place; their Rule is set to ID.
type CustomRule struct {
	// ID is the rule ID, unique within the plugin.
	ID string
	// Path is the path the rule's findings are at, for the docs.
	Path string
	// Summary describes the rule, for the docs.
	Summary string
	// Replace reports that Check plans replacements: the rule's effect is
	// EffectReplace, so it runs only where replacements are allowed. Without
	// it, the replacements Check returns are dropped. Report diagnostics that
	// must run without replacements from a separate rule.
	Replace bool
	Check   func(Diff) DiffResult
}

// Effect is what a rule does to a resource. Policy allows the effects other
// than EffectDiagnostics per resource type.
type Effect string

const (
	// EffectDiagnostics rules report findings at plan time.
	EffectDiagnostics Effect = "diagnostics"
	// EffectReplace rules plan replacing the resource.
	EffectReplace Effect = "replace"
	// EffectRequest rules change the request azapi_resource sends.
	EffectRequest Effect = "request"
	// EffectDrift rules keep the configured value in state where Azure
	// writes it differently.
	EffectDrift Effect = "drift"
)

// Effects lists every effect a policy can allow, in a fixed order.
var Effects = []Effect{EffectReplace, EffectRequest, EffectDrift}

// RuleKind is the Rules field a rule is declared in. A rule's ID is its kind,
// a colon and its path, e.g. "force_new:properties.isHnsEnabled", unless the
// declaration names it: a CustomizeDiff rule, or a Requirement with an ID.
// The Unsupported rule's ID is its kind.
type RuleKind string

const (
	KindUnsupported      RuleKind = "unsupported"
	KindValidate         RuleKind = "validate"
	KindDeprecated       RuleKind = "deprecated"
	KindForceNew         RuleKind = "force_new"
	KindRequirement      RuleKind = "requirement"
	KindTransition       RuleKind = "transition"
	KindRetired          RuleKind = "retired"
	KindCustomizeDiff    RuleKind = "customize_diff"
	KindPreserveChildren RuleKind = "preserve_children"
	KindOmitOnUpdate     RuleKind = "omit_on_update"
	KindClearOnRemove    RuleKind = "clear_on_remove"
	KindRequiredOnCreate RuleKind = "required_on_create"
	KindEquivalent       RuleKind = "equivalent"
	KindListKeys         RuleKind = "list_keys"
)

// ID returns the ID of the rule of kind k at the path raw.
func (k RuleKind) ID(raw string) string {
	return string(k) + ":" + raw
}

// RuleInfo describes one rule of a plugin: its ID, which findings carry and
// Policy.Disabled lists, the Rules field it is declared in, its effect, the
// path it is about and a summary.
type RuleInfo struct {
	ID      string
	Kind    RuleKind
	Effect  Effect
	Path    string
	Summary string
}

type severityCheck struct {
	check    Check
	severity Severity
}

type validateRule struct {
	id     string
	raw    string
	path   path
	checks []severityCheck
	// known is set when a check is KnownValues.
	known bool
}

type equivalentRule struct {
	id string
	fn Equivalence
}

// rulePath is a path a rule reads, for the resolve gate.
type rulePath struct {
	kind string
	raw  string
}

// RuleInfos returns the rules of p in declaration order of the Rules fields.
func (p *Plugin) RuleInfos() []RuleInfo {
	return p.infos
}

// Revision identifies the paths p keeps remote values for; a change in them
// invalidates remote values kept by an earlier revision.
func (p *Plugin) Revision() string {
	return p.revision
}

// Verified reports whether p is enforced and was verified with apiVersion.
func (p *Plugin) Verified(apiVersion string) bool {
	return p.Enforce && slices.ContainsFunc(p.VerifiedVersions, func(v string) bool { return strings.EqualFold(v, apiVersion) })
}

func (p *Plugin) compile() error {
	if p.Type == "" {
		return fmt.Errorf("type is empty")
	}
	if err := p.Versions.validate(); err != nil {
		return err
	}
	switch {
	case p.Enforce && len(p.VerifiedVersions) == 0:
		return fmt.Errorf("an enforced plugin needs VerifiedVersions")
	case !p.Enforce && len(p.VerifiedVersions) != 0:
		return fmt.Errorf("VerifiedVersions is set, but the plugin is not enforced")
	}
	r := p.Rules
	p.refs = nil
	p.infos = nil
	ids := map[string]bool{}
	info := func(id string, kind RuleKind, effect Effect, at, summary string) error {
		if id == "" || strings.ContainsAny(id, " \t\n") {
			return fmt.Errorf("rule ID %q is empty or has spaces", id)
		}
		if ids[id] {
			return fmt.Errorf("rule ID %q is used by more than one rule; set an ID to tell them apart", id)
		}
		ids[id] = true
		p.infos = append(p.infos, RuleInfo{ID: id, Kind: kind, Effect: effect, Path: at, Summary: summary})
		return nil
	}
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
	// remote collects the paths whose remote values are kept.
	var remote []string
	keep := func(raws ...string) {
		for _, raw := range raws {
			if !strings.HasPrefix(raw, ".") && !slices.Contains(remote, raw) {
				remote = append(remote, raw)
			}
		}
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

	if r.Unsupported != "" {
		if err := info(string(KindUnsupported), KindUnsupported, EffectDiagnostics, "type", r.Unsupported); err != nil {
			return err
		}
	}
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
		rule := validateRule{id: KindValidate.ID(raw), raw: raw, path: parsed}
		for _, check := range checks {
			if nestsDirectCheck(check) {
				return fmt.Errorf("validate path %q: KnownValues and AsWarning must be direct checks, not inside All, Any or AsWarning", raw)
			}
			sc := severityCheck{check: check}
			if w, ok := check.(warning); ok {
				sc = severityCheck{check: w.check, severity: Warning}
			}
			if _, ok := sc.check.(knownValues); ok {
				rule.known = true
				sc.severity = Warning
			}
			rule.checks = append(rule.checks, sc)
		}
		if err := info(rule.id, KindValidate, EffectDiagnostics, raw, describeChecks(checks)); err != nil {
			return err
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
		id := KindDeprecated.ID(raw)
		if err := info(id, KindDeprecated, EffectDiagnostics, raw, r.Deprecated[raw]); err != nil {
			return err
		}
		p.validate = append(p.validate, validateRule{id: id, raw: raw, path: parsed,
			checks: []severityCheck{{check: deprecation(r.Deprecated[raw]), severity: Warning}}})
	}
	for _, raw := range sortedKeys(r.Defaults) {
		if r.Defaults[raw] == nil {
			return fmt.Errorf("defaults path %q has no value", raw)
		}
		if _, err := ref("defaults", raw, false); err != nil {
			return err
		}
	}
	p.forceNew = nil
	for _, raw := range r.ForceNew {
		parsed, err := ref("force_new", raw, false)
		if err != nil {
			return err
		}
		if err := info(KindForceNew.ID(raw), KindForceNew, EffectReplace, raw, "cannot be changed in place, so a change replaces the resource"); err != nil {
			return err
		}
		p.forceNew = append(p.forceNew, parsed)
		keep(raw)
	}
	for i, req := range r.Requirements {
		if err := req.validate(); err != nil {
			return fmt.Errorf("requirement %d (%s): %w", i, req.Path, err)
		}
		severity := "error"
		if req.Severity == Warning {
			severity = "warning"
		}
		if err := info(req.RuleID(), KindRequirement, EffectDiagnostics, req.Path, severity+": "+req.Message); err != nil {
			return err
		}
		// validate has parsed every path; record them for the resolve gate.
		for _, raw := range req.gatePaths() {
			p.refs = append(p.refs, rulePath{kind: "requirement", raw: raw})
		}
		keep(req.When.Paths()...)
		keep(req.Then.Paths()...)
		for _, m := range placeholder.FindAllStringSubmatch(req.Message, -1) {
			keep(m[1])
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
		rule := transitionRule{raw: raw, path: parsed, transitions: transitions}
		var diagnostics, replacements []string
		for i, t := range transitions {
			if err := t.validate(); err != nil {
				return fmt.Errorf("transition %d of %q: %w", i, raw, err)
			}
			switch t.Outcome {
			case Reject, Warn:
				diagnostics = append(diagnostics, t.Message)
			case Replace:
				replacements = append(replacements, t.Message)
			}
		}
		if len(diagnostics) != 0 {
			rule.id = KindTransition.ID(raw)
			if err := info(rule.id, KindTransition, EffectDiagnostics, raw, strings.Join(diagnostics, "; ")); err != nil {
				return err
			}
		}
		if len(replacements) != 0 {
			rule.replaceID = KindTransition.ID(raw) + ":replace"
			if err := info(rule.replaceID, KindTransition, EffectReplace, raw, strings.Join(replacements, "; ")); err != nil {
				return err
			}
		}
		p.transitions = append(p.transitions, rule)
		keep(raw)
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
		summary := fmt.Sprintf("%s retired: %s", strings.Join(ret.Values, ", "), ret.Message)
		if ret.Since != "" {
			summary = fmt.Sprintf("%s retired from %s: %s", strings.Join(ret.Values, ", "), ret.Since, ret.Message)
		}
		if ret.Severity == Warning {
			summary = "warning: " + summary
		}
		if err := info(KindRetired.ID(ret.Path), KindRetired, EffectDiagnostics, ret.Path, summary); err != nil {
			return err
		}
		p.retired = append(p.retired, retirementRule{path: parsed, Retirement: ret})
		keep(ret.Path)
	}
	for _, c := range r.CustomizeDiff {
		if c.Check == nil {
			return fmt.Errorf("customize_diff %q has no Check", c.ID)
		}
		effect := EffectDiagnostics
		if c.Replace {
			effect = EffectReplace
		}
		if err := info(c.ID, KindCustomizeDiff, effect, c.Path, c.Summary); err != nil {
			return err
		}
	}
	for _, raw := range r.RemotePaths {
		if _, err := ref("remote_paths", raw, false); err != nil {
			return err
		}
		keep(raw)
	}
	requests := func(kind RuleKind, summary string, rules []RequestRule) ([]requestRule, error) {
		out := make([]requestRule, 0, len(rules))
		for _, rule := range rules {
			if rule.Evidence == "" {
				return nil, fmt.Errorf("%s path %q has no Evidence", kind, rule.Path)
			}
			parsed, err := ref(string(kind), rule.Path, false)
			if err != nil {
				return nil, err
			}
			if rule.SendChanges && kind != KindOmitOnUpdate {
				return nil, fmt.Errorf("%s path %q: SendChanges is for OmitOnUpdate only", kind, rule.Path)
			}
			id := kind.ID(rule.Path)
			ruleSummary := summary
			if rule.SendChanges {
				ruleSummary = "is sent on update only when it differs from the value Azure has"
			}
			if err := info(id, kind, EffectRequest, rule.Path, ruleSummary); err != nil {
				return nil, err
			}
			out = append(out, requestRule{id: id, kind: kind, path: parsed, RequestRule: rule})
		}
		return out, nil
	}
	var err error
	if p.preserveChildren, err = requests(KindPreserveChildren, "an update that omits it resends the value Azure has", r.PreserveChildren); err != nil {
		return err
	}
	if p.omitOnUpdate, err = requests(KindOmitOnUpdate, "is sent only on create", r.OmitOnUpdate); err != nil {
		return err
	}
	if p.clearOnRemove, err = requests(KindClearOnRemove, "removing it from the configuration sends null to clear it", r.ClearOnRemove); err != nil {
		return err
	}
	// An omitted value would decide whether a copy or clear applies, so the
	// request rules' decisions would depend on their order.
	for _, omit := range r.OmitOnUpdate {
		for _, other := range append(slices.Clone(r.PreserveChildren), r.ClearOnRemove...) {
			if overlaps(omit.Path, other.Path) {
				return fmt.Errorf("omit_on_update path %q overlaps the request rule path %q", omit.Path, other.Path)
			}
		}
	}
	p.requiredOnCreate = nil
	for _, rule := range r.RequiredOnCreate {
		switch {
		case rule.Value == nil:
			return fmt.Errorf("required_on_create path %q has no value", rule.Path)
		case rule.Evidence == "" || rule.Upstream == "":
			return fmt.Errorf("required_on_create path %q needs Evidence and Upstream", rule.Path)
		}
		for _, raw := range rule.When.Paths() {
			if _, err := ref("required_on_create", raw, false); err != nil {
				return err
			}
		}
		parsed, err := ref("required_on_create", rule.Path, false)
		if err != nil {
			return err
		}
		id := KindRequiredOnCreate.ID(rule.Path)
		if err := info(id, KindRequiredOnCreate, EffectRequest, rule.Path, "a create request that omits it sends "+display(jsonValue(rule.Value))); err != nil {
			return err
		}
		p.requiredOnCreate = append(p.requiredOnCreate, requiredRule{id: id, path: parsed, RequiredValue: rule})
	}
	p.equivalent = make(map[string]equivalentRule, len(r.Equivalent))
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
		id := KindEquivalent.ID(raw)
		if err := info(id, KindEquivalent, EffectDrift, raw, "a remote value written differently counts as the configured value"); err != nil {
			return err
		}
		p.equivalent[key] = equivalentRule{id: id, fn: r.Equivalent[raw]}
	}
	p.listKeys = make(map[string]string, len(r.ListKeys))
	p.listKeyIDs = make(map[string]string, len(r.ListKeys))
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
		id := KindListKeys.ID(raw)
		if err := info(id, KindListKeys, EffectDrift, raw, "items match by "+r.ListKeys[raw]); err != nil {
			return err
		}
		p.listKeys[key] = r.ListKeys[raw]
		p.listKeyIDs[key] = id
	}
	p.remote = make([]path, len(remote))
	for i, raw := range remote {
		// Every collected path was parsed above.
		p.remote[i], _ = parseFlatPath(raw)
	}
	h := fnv.New64a()
	fmt.Fprintf(h, "%s\n%s\n", strings.ToLower(p.Type), p.Versions)
	sorted := slices.Clone(remote)
	slices.Sort(sorted)
	for _, raw := range sorted {
		fmt.Fprintln(h, raw)
	}
	p.revision = fmt.Sprintf("%016x", h.Sum64())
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
// embedded index later. Whether prerelease versions are included is up to the
// plugin (see Plugin.Previews).
type VersionRange struct {
	From  string
	Until string
}

// From returns an open-ended range starting at version.
func From(version string) VersionRange {
	return VersionRange{From: version}
}

// Contains reports whether apiVersion falls inside the range by its date.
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

// IsPrerelease reports whether apiVersion has a suffix after its date, e.g.
// 2024-01-01-preview.
func IsPrerelease(apiVersion string) bool {
	_, ok := versionDate(apiVersion)
	return ok && len(apiVersion) > 10
}

// Covers reports whether p applies to apiVersion: inside Versions, and stable
// unless p includes previews.
func (p *Plugin) Covers(apiVersion string) bool {
	return p.Versions.Contains(apiVersion) && (p.Previews || !IsPrerelease(apiVersion))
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
		if p.Covers(apiVersion) {
			return p
		}
	}
	return nil
}

// HasType reports whether a plugin covers resourceType in any API version.
func (r *Registry) HasType(resourceType string) bool {
	return len(r.byType[strings.ToLower(resourceType)]) != 0
}

// HasRule reports whether a plugin of resourceType has a rule with id in any
// API version.
func (r *Registry) HasRule(resourceType, id string) bool {
	for _, p := range r.byType[strings.ToLower(resourceType)] {
		for _, info := range p.infos {
			if info.ID == id {
				return true
			}
		}
	}
	return false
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

// overlaps reports whether one of two flat paths is the other or under it.
func overlaps(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+".") || strings.HasPrefix(b, a+".")
}
