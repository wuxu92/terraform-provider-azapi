package acceptance

import (
	"fmt"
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
	resends
	omits
	clears
	sendsOnCreate
	noDrift
)

var kindNames = map[scriptKind]string{
	flagsOnCreate:    "FlagsOnCreate",
	warnsOnCreate:    "WarnsOnCreate",
	rejectsChange:    "RejectsChange",
	warnsOnChange:    "WarnsOnChange",
	replacesOnChange: "ReplacesOnChange",
	keepsInPlace:     "KeepsInPlace",
	preserves:        "Preserves",
	resends:          "Resends",
	omits:            "Omits",
	clears:           "Clears",
	sendsOnCreate:    "SendsOnCreate",
	noDrift:          "NoDrift",
}

// requestPrefix is the rule ID prefix of the request rules each request
// script exercises.
var requestPrefix = map[scriptKind]string{
	preserves:     "preserve_children:",
	resends:       "resend_immutable:",
	omits:         "omit_on_update:",
	clears:        "clear_on_remove:",
	sendsOnCreate: "required_on_create:",
}

// Script is what a case does with the resource, built by one of the
// functions below. Bodies are merged over Fixture.Envelope. A change script
// first creates the resource with from and every rule on, then plans or
// applies to.
type Script struct {
	kind     scriptKind
	from, to M
	expect   string
	evidence Evidence
	checks   []RemoteCheck
}

func (s Script) String() string {
	return kindNames[s.kind]
}

func (s Script) change() bool {
	return s.from != nil
}

// applies reports whether the live script creates the resource.
func (s Script) applies() bool {
	switch s.kind {
	case flagsOnCreate, warnsOnCreate:
		return s.evidence.kind == evidenceIgnores || s.evidence.kind == evidenceAccepts
	}
	return true
}

// diagnostic reports whether the script expects a finding.
func (s Script) diagnostic() bool {
	switch s.kind {
	case flagsOnCreate, warnsOnCreate, rejectsChange, warnsOnChange:
		return true
	}
	return false
}

func (s Script) severity() plugins.Severity {
	switch s.kind {
	case warnsOnCreate, warnsOnChange:
		return plugins.Warning
	}
	return plugins.Error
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

// KeepsInPlace creates from, then updates it to to in place: the rules,
// e.g. a ForceNew path whose omitted value Azure defaults to the planned one,
// or an allowed transition, plan no replacement.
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

// Resends is Preserves for a ResendImmutable rule.
func Resends(from, to M, ev Evidence, checks ...RemoteCheck) Script {
	return Script{kind: resends, from: from, to: to, evidence: ev, checks: checks}
}

// Omits is Preserves for an OmitOnUpdate rule: to sets the property.
func Omits(from, to M, ev Evidence, checks ...RemoteCheck) Script {
	return Script{kind: omits, from: from, to: to, evidence: ev, checks: checks}
}

// Clears is Preserves for a ClearOnRemove rule: from sets the property and
// to removes it.
func Clears(from, to M, ev Evidence, checks ...RemoteCheck) Script {
	return Script{kind: clears, from: from, to: to, evidence: ev, checks: checks}
}

// SendsOnCreate creates body, which omits a property a RequiredOnCreate rule
// sends. With the rule off, ev is what Azure does with the create; with it
// on, checks hold after it.
func SendsOnCreate(body M, ev Evidence, checks ...RemoteCheck) Script {
	return Script{kind: sendsOnCreate, to: body, evidence: ev, checks: checks}
}

// NoDrift creates body, which Azure writes differently as remote describes:
// with the rules on the next plan is empty; with them off it is not. Offline,
// remote is applied to body to make the document Azure returns.
func NoDrift(body M, remote ...RemoteCheck) Script {
	return Script{kind: noDrift, to: body, checks: remote}
}

// NoDiff creates from, as another client writes the resource past the checks
// of the provider (schema validation is off in every step), then plans to,
// the same resource written differently: with the rules on the plan is
// empty; with them off it is not. remote holds for from as Azure returns it,
// and offline it is applied to from to make the document Azure returns.
func NoDiff(from, to M, remote ...RemoteCheck) Script {
	return Script{kind: noDrift, from: from, to: to, checks: remote}
}

// validateScript reports script shapes the live steps cannot run.
func (c Case) validateScript() []string {
	s := c.Script
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	switch s.kind {
	case flagsOnCreate, warnsOnCreate, sendsOnCreate, noDrift:
		if s.to == nil {
			add("%s needs a body", s)
		}
	default:
		if s.from == nil || s.to == nil {
			add("%s needs from and to", s)
		}
	}
	if s.diagnostic() && strings.TrimSpace(s.expect) == "" {
		add("%s needs the message it expects", s)
	}
	ev := s.evidence
	switch s.kind {
	case keepsInPlace, noDrift:
	case warnsOnCreate, warnsOnChange:
		if ev.kind == evidenceNone && ev.reason == "" {
			add("%s needs evidence, or NoEvidence with a reason", s)
		}
	default:
		if ev.kind == evidenceNone {
			add("%s needs Azure evidence: NoEvidence is for warnings only", s)
		}
	}
	if ev.kind == evidenceRejects && ev.pattern == "" {
		add("AzureRejects needs a pattern")
	}
	if s.kind == noDrift {
		if len(s.checks) == 0 {
			add("NoDrift needs the remote values Azure writes differently")
		}
		for _, rc := range s.checks {
			if rc.kind == remoteLen {
				add("NoDrift cannot use RemoteLen")
			}
		}
	}
	return problems
}
