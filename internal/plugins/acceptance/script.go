package acceptance

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

type scriptKind int

const (
	flagsOnCreate scriptKind = iota
	warnsOnCreate
	rejectsChange
	warnsOnChange
	replacesOnChange
	keepsInPlace
	preserves
	omits
	sendsOnCreate
	noDrift
	noDiff
	scriptKinds
)

// evidenceNeed is whether a script needs Azure evidence for its off-half.
type evidenceNeed int

const (
	// evidenceRequired: Azure's answer with the rules off is the reason
	// the rules exist.
	evidenceRequired evidenceNeed = iota
	// evidenceOptional: a warning may say with NoEvidence why Azure has no
	// answer.
	evidenceOptional
	// evidenceUnused: the script has no off-half request, e.g. KeepsInPlace,
	// whose rules can only add a replacement, or a drift script, whose
	// off-half is a plan that is not empty.
	evidenceUnused
)

// kindSpec is what the framework knows about one kind of script. A new kind
// is defined by its entry in kinds and its builder function.
type kindSpec struct {
	name string
	// change scripts create from, then plan or apply to; the others have
	// a body only.
	change bool
	// diagnostic scripts expect a finding of severity.
	diagnostic bool
	severity   plugins.Severity
	// effects are the effects of the rules the script can exercise, and
	// ruleKind restricts request scripts to the rules of one request field.
	effects  []plugins.Effect
	ruleKind plugins.RuleKind
	evidence evidenceNeed
	// live returns the Terraform steps of a case, and replay checks the
	// case offline.
	live   func(r *runner) []step
	replay func(x *replay)
}

var kinds [scriptKinds]kindSpec

func init() {
	diagnostics := []plugins.Effect{plugins.EffectDiagnostics, plugins.EffectReplace}
	request := func(name string, ruleKind plugins.RuleKind, change bool) kindSpec {
		return kindSpec{name: name, change: change, effects: []plugins.Effect{plugins.EffectRequest}, ruleKind: ruleKind,
			live: (*runner).requestSteps, replay: (*replay).request}
	}
	kinds = [scriptKinds]kindSpec{
		flagsOnCreate: {name: "FlagsOnCreate", diagnostic: true, severity: plugins.Error, effects: diagnostics,
			live: (*runner).diagnosticSteps, replay: (*replay).diagnostic},
		warnsOnCreate: {name: "WarnsOnCreate", diagnostic: true, severity: plugins.Warning, effects: diagnostics, evidence: evidenceOptional,
			live: (*runner).diagnosticSteps, replay: (*replay).diagnostic},
		rejectsChange: {name: "RejectsChange", change: true, diagnostic: true, severity: plugins.Error, effects: diagnostics,
			live: (*runner).diagnosticSteps, replay: (*replay).diagnostic},
		warnsOnChange: {name: "WarnsOnChange", change: true, diagnostic: true, severity: plugins.Warning, effects: diagnostics, evidence: evidenceOptional,
			live: (*runner).diagnosticSteps, replay: (*replay).diagnostic},
		replacesOnChange: {name: "ReplacesOnChange", change: true, effects: []plugins.Effect{plugins.EffectReplace},
			live: (*runner).replaceSteps, replay: (*replay).replaces},
		keepsInPlace: {name: "KeepsInPlace", change: true, effects: diagnostics, evidence: evidenceUnused,
			live: (*runner).keepSteps, replay: (*replay).keeps},
		preserves:     request("Preserves", plugins.KindPreserveChildren, true),
		omits:         request("Omits", plugins.KindOmitOnUpdate, true),
		sendsOnCreate: request("SendsOnCreate", plugins.KindRequiredOnCreate, false),
		noDrift: {name: "NoDrift", effects: []plugins.Effect{plugins.EffectDrift}, evidence: evidenceUnused,
			live: (*runner).noDriftSteps, replay: (*replay).drift},
		noDiff: {name: "NoDiff", change: true, effects: []plugins.Effect{plugins.EffectDrift}, evidence: evidenceUnused,
			live: (*runner).noDiffSteps, replay: (*replay).drift},
	}
}

// Script is what a case does with the resource, built by one of the
// functions below. Bodies are merged over Fixture.Envelope. A change script
// first creates the resource with from and every rule on, then plans or
// applies to.
type Script struct {
	kind     scriptKind
	from, to M
	// changed are a drift script's genuine changes.
	changed  Changes
	expect   string
	evidence Evidence
	checks   []RemoteCheck
	// through is the body a change script updates from to before to, and
	// throughChecks hold after that update.
	through       M
	throughChecks []RemoteCheck
	// nullShowsDiff expects the plan after a request script's update with
	// every rule on not to be empty.
	nullShowsDiff bool
}

func (s Script) spec() kindSpec {
	return kinds[s.kind]
}

func (s Script) String() string {
	return s.spec().name
}

func (s Script) change() bool {
	return s.spec().change
}

// createsResource reports whether the live script leaves a resource of the
// suite's type in Azure. A create diagnostic sends its off-half request too,
// but Azure creates the resource only when it takes the request.
func (s Script) createsResource() bool {
	if k := s.spec(); k.diagnostic && !k.change {
		return s.evidence.kind == evidenceIgnores || s.evidence.kind == evidenceAccepts
	}
	return true
}

// FlagsOnCreate plans creating body: the rules report an error whose message
// contains expect. With the rules and schema validation off, ev is what Azure
// does with the request.
func FlagsOnCreate(body M, expect string, ev Evidence) Script {
	return Script{kind: flagsOnCreate, to: body, expect: expect, evidence: ev}
}

// WarnsOnCreate is FlagsOnCreate for a warning.
func WarnsOnCreate(body M, expect string, ev Evidence) Script {
	return Script{kind: warnsOnCreate, to: body, expect: expect, evidence: ev}
}

// RejectsChange creates from, then plans to: the rules report an error whose
// message contains expect. With the rules off, ev is what Azure does with the
// update.
func RejectsChange(from, to M, expect string, ev Evidence) Script {
	return Script{kind: rejectsChange, from: from, to: to, expect: expect, evidence: ev}
}

// WarnsOnChange is RejectsChange for a warning.
func WarnsOnChange(from, to M, expect string, ev Evidence) Script {
	return Script{kind: warnsOnChange, from: from, to: to, expect: expect, evidence: ev}
}

// ReplacesOnChange creates from, then applies to: the rules replace the
// resource. With the rules off, the plan updates it in place and ev is what
// Azure does with the update.
func ReplacesOnChange(from, to M, ev Evidence) Script {
	return Script{kind: replacesOnChange, from: from, to: to, evidence: ev}
}

// Saying requires a replacement of a ReplacesOnChange script to explain
// itself with fragment, e.g. to tell apart transitions that differ only in
// their message.
func (s Script) Saying(fragment string) Script {
	s.expect = fragment
	return s
}

// Through has a change script update the resource it creates from to body,
// with every rule on, before it plans or applies to: Azure then has values
// the configuration no longer sets, e.g. a create-only property the update
// omits, which the prior state lacks. remote holds for the resource as Azure
// returns it after the update; offline it is applied to body to make the
// document Azure returns, the remote values the rules read. The update must
// apply in place.
func (s Script) Through(body M, remote ...RemoteCheck) Script {
	s.through = body
	s.throughChecks = remote
	return s
}

// NullShowsDiff marks a request script whose to sets a rule's property to
// null while Azure keeps a value there: without ignore_null_property,
// azapi_resource refreshes the value Azure returns into the state, so the
// plan after the update with every rule on is not empty. The live case
// expects that plan to update the resource.
func (s Script) NullShowsDiff() Script {
	s.nullShowsDiff = true
	return s
}

// KeepsInPlace creates from, then updates it to to in place: the rules,
// e.g. a ForceNew path whose omitted value Azure defaults to the planned one,
// or an allowed transition, plan no replacement. It has no live off-half:
// disabling a replace rule can only remove a replacement. Instead
// RequireCoverage requires another case of the rules to replace or reject a
// change, and some removal from the rules, e.g. of the Defaults entry or the
// allowing transition, to make the case replace.
func KeepsInPlace(from, to M) Script {
	return Script{kind: keepsInPlace, from: from, to: to}
}

// Preserves creates from, then applies to, which omits a property a
// PreserveChildren rule resends. With the rule off, ev is what Azure does
// with the update; with it on, checks hold after the update. to must change
// a property besides the rule's, so the update is seen to apply.
func Preserves(from, to M, ev Evidence, checks ...RemoteCheck) Script {
	return Script{kind: preserves, from: from, to: to, evidence: ev, checks: checks}
}

// Omits is Preserves for an OmitOnUpdate rule: to sets the property.
func Omits(from, to M, ev Evidence, checks ...RemoteCheck) Script {
	return Script{kind: omits, from: from, to: to, evidence: ev, checks: checks}
}

// SendsOnCreate creates body, which omits a property a RequiredOnCreate rule
// sends. With the rule off, ev is what Azure does with the create; with it
// on, checks hold after it.
func SendsOnCreate(body M, ev Evidence, checks ...RemoteCheck) Script {
	return Script{kind: sendsOnCreate, to: body, evidence: ev, checks: checks}
}

// Changes are the genuine changes of a drift script, by rule ID: for each
// rule of the case, its body with a different value of that rule's property
// only.
type Changes map[string]M

// NoDrift creates body, which Azure writes differently as remote describes:
// with the rules on the next plan is empty; with them off it is not. changed
// has a genuine change for each rule: with every rule on, its plan updates
// the resource, so no rule hides a real difference. Offline, remote is
// applied to body to make the document Azure returns, and each rule alone
// off must make it drift.
func NoDrift(body M, changed Changes, remote ...RemoteCheck) Script {
	return Script{kind: noDrift, to: body, changed: changed, checks: remote}
}

// NoDiff creates from, as another client writes the resource past the checks
// of the provider (schema validation is off in every step), then plans to,
// the same resource written differently: with the rules on the plan is
// empty; with them off it is not. remote holds for from as Azure returns it,
// and offline it is applied to from to make the document Azure returns.
// changed has a genuine change of to for each rule, as for NoDrift.
func NoDiff(from, to M, changed Changes, remote ...RemoteCheck) Script {
	return Script{kind: noDiff, from: from, to: to, changed: changed, checks: remote}
}

// validateScript reports script shapes the live steps cannot run.
func (c Case) validateScript() []string {
	s := c.Script
	k := s.spec()
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	switch {
	case k.change && (s.from == nil || s.to == nil):
		add("%s needs from and to", s)
	case !k.change && s.to == nil:
		add("%s needs a body", s)
	}
	if k.diagnostic && strings.TrimSpace(s.expect) == "" {
		add("%s needs the message it expects", s)
	}
	ev := s.evidence
	switch k.evidence {
	case evidenceOptional:
		if ev.kind == evidenceNone && ev.reason == "" {
			add("%s needs evidence, or NoEvidence with a reason", s)
		}
	case evidenceRequired:
		if ev.kind == evidenceNone {
			add("%s needs Azure evidence: NoEvidence is for warnings only", s)
		}
	}
	if ev.kind == evidenceRejects && ev.pattern == "" {
		add("AzureRejects needs a pattern")
	}
	if s.through != nil {
		if !k.change || s.kind == noDiff {
			add("%s cannot go through another body", s)
		}
		for _, rc := range s.throughChecks {
			if rc.kind == remoteLen {
				add("the Through checks cannot use RemoteLen")
			}
		}
	}
	if s.nullShowsDiff && k.ruleKind == "" {
		add("NullShowsDiff is for request scripts only")
	}
	if s.kind == noDrift || s.kind == noDiff {
		if len(s.checks) == 0 {
			add("%s needs the remote values Azure writes differently", s)
		}
		for _, id := range c.Rules {
			if s.changed[id] == nil {
				add("%s needs a genuine change of rule %s", s, id)
			}
		}
		for _, id := range sortedKeys(s.changed) {
			if !slices.Contains(c.Rules, id) {
				add("%s has a genuine change of rule %s, which the case does not name", s, id)
			}
		}
		for _, rc := range s.checks {
			if rc.kind == remoteLen {
				add("%s cannot use RemoteLen", s)
			}
		}
	}
	return problems
}

// fits reports whether a script of kind k can exercise a rule.
func (k kindSpec) fits(info plugins.RuleInfo) error {
	for _, e := range k.effects {
		if info.Effect == e && (k.ruleKind == "" || info.Kind == k.ruleKind) {
			return nil
		}
	}
	return fmt.Errorf("a %s case cannot exercise a %s rule of %s", k.name, info.Effect, info.Kind)
}
