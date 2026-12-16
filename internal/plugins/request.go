package plugins

import (
	"fmt"
	"slices"
)

// RequestRule adjusts the request at one path. Evidence records how the API
// behavior the rule works around was confirmed, for an omitted value and for
// an explicitly cleared one; Upstream links the issue asking the API or its
// specification to change, so the rule can be removed once it ships.
type RequestRule struct {
	Path     string
	Evidence string
	Upstream string
	// SendChanges, for OmitOnUpdate only, omits the value only when it is the
	// same as the value Azure has (see Same value; Defaults when Azure does
	// not report the property). A changed value is sent, so the API decides
	// on it instead of the update dropping it silently.
	SendChanges bool
}

// RequiredValue is a property the API requires in a create request although
// its definition marks it optional: the request sends Value when it omits the
// property (absent or null) and When holds for the request. Missing objects on
// the way are created. Upstream is required.
type RequiredValue struct {
	Path     string
	Value    any
	When     Condition
	Evidence string
	Upstream string
}

// Put is the request azapi_resource is about to send.
type Put struct {
	// Body is the request body, edited in place.
	Body map[string]any
	// Update is true when the request updates an existing resource.
	Update bool
	// Remote is the resource as Azure returns it before an update when
	// PutNeedsRemote reports true; nil otherwise.
	Remote map[string]any
	// Owned lists the ClearOnRemove paths the configuration set when the
	// resource was last created or updated (see OwnedPaths).
	Owned []string
	// Writable reduces a document to the properties the API accepts in a
	// request. PreserveChildren applies it to the values it copies from
	// Remote; nil keeps them whole.
	Writable func(map[string]any) map[string]any
}

type requestRule struct {
	id   string
	kind RuleKind
	path path
	RequestRule
}

type requiredRule struct {
	id   string
	path path
	RequiredValue
}

// absent reports whether doc lacks a value at p (absent or null).
func absent(doc map[string]any, p path) bool {
	return lookupValue(doc, p) == nil
}

// explicitNull reports whether doc has null at p.
func explicitNull(doc map[string]any, p path) bool {
	v, ok := p.lookup(doc)
	return ok && v == nil
}

// parentPresent reports whether doc has the object that holds p's last segment.
func parentPresent(doc map[string]any, p path) bool {
	if len(p) == 1 {
		return doc != nil
	}
	_, ok := lookupValue(doc, p[:len(p)-1]).(map[string]any)
	return ok
}

// PutNeedsRemote reports whether PreparePut would read Put.Remote for an
// update of body: a PreserveChildren path body omits, a ResendImmutable path
// whose parent body has but whose value it omits, an owned ClearOnRemove path
// body omits, or a SendChanges OmitOnUpdate path body sets. skip reports rule
// IDs that do not apply; nil skips none.
func (p *Plugin) PutNeedsRemote(body map[string]any, owned []string, skip func(id string) bool) bool {
	for _, r := range p.omitOnUpdate {
		if r.SendChanges && !skipped(skip, r.id) && !absent(body, r.path) {
			return true
		}
	}
	return len(p.remoteEdits(body, owned, skip)) != 0
}

// unchanged reports whether v, the value an update sends at r's path, is the
// same as the value Azure has in remote, or Rules.Defaults when remote lacks
// it. Without remote it is not known, and v counts as changed.
func (p *Plugin) unchanged(r requestRule, v any, remote map[string]any) bool {
	if remote == nil {
		return false
	}
	have := lookupValue(remote, r.path)
	if have == nil {
		have = jsonValue(p.Rules.Defaults[r.Path])
	}
	return have != nil && p.same(r.Path, v, have)
}

// remoteEdits returns the update rules that copy or clear values Azure has.
func (p *Plugin) remoteEdits(body map[string]any, owned []string, skip func(string) bool) []requestRule {
	var out []requestRule
	for _, r := range p.preserveChildren {
		if !skipped(skip, r.id) && absent(body, r.path) {
			out = append(out, r)
		}
	}
	for _, r := range p.resendImmutable {
		if !skipped(skip, r.id) && absent(body, r.path) && parentPresent(body, r.path) {
			out = append(out, r)
		}
	}
	for _, r := range p.clearOnRemove {
		if !skipped(skip, r.id) && absent(body, r.path) && slices.Contains(owned, r.Path) {
			out = append(out, r)
		}
	}
	return out
}

// ClearsOnUpdate reports whether an update of body would clear a value Azure
// has in remote: an owned ClearOnRemove path that body omits. Such an update
// is not a no-op even when every value body sets matches remote. skip is as
// for PreparePut.
func (p *Plugin) ClearsOnUpdate(body, remote map[string]any, owned []string, skip func(id string) bool) bool {
	for _, r := range p.clearOnRemove {
		if !skipped(skip, r.id) && absent(body, r.path) && slices.Contains(owned, r.Path) && !absent(remote, r.path) {
			return true
		}
	}
	return false
}

func skipped(skip func(string) bool, id string) bool {
	return skip != nil && skip(id)
}

// PreparePut applies the request rules to put.Body:
//
//   - On update, OmitOnUpdate deletes its paths: an explicit null always, and
//     a SendChanges value only when it is the same as in put.Remote. Then with put.Remote
//     PreserveChildren copies an omitted value from Azure (creating missing
//     objects and keeping only writable properties), ResendImmutable copies an
//     omitted value whose parent the request has, and ClearOnRemove sends null
//     for an owned path the request omits while Azure has a value.
//   - On create, RequiredOnCreate sends its value when the request omits it.
//
// It returns the edits it made, one finding per path. skip reports rule IDs
// that do not apply; nil skips none.
func (p *Plugin) PreparePut(put *Put, skip func(id string) bool) []Finding {
	var edits []Finding
	edit := func(id, raw, message string) {
		edits = append(edits, Finding{Rule: id, Path: raw, Message: message, Severity: Warning})
	}
	if !put.Update {
		s := scope{doc: put.Body, fallback: p.fallback(Diff{})}
		for _, r := range p.requiredOnCreate {
			if skipped(skip, r.id) || !absent(put.Body, r.path) {
				continue
			}
			if holds, known := r.When.holds(s); !known || !holds {
				continue
			}
			r.path.set(put.Body, r.Value)
			edit(r.id, r.Path, "was omitted, so the request sends "+display(r.Value))
		}
		return edits
	}
	for _, r := range p.omitOnUpdate {
		v := lookupValue(put.Body, r.path)
		switch {
		case skipped(skip, r.id):
			continue
		case explicitNull(put.Body, r.path):
			// A null sets nothing, and sending it can be rejected as a
			// change like any other value: omitting it is always safe.
			r.path.delete(put.Body)
			edit(r.id, r.Path, "is null, so the update omits it")
			continue
		case v == nil:
			continue
		}
		if r.SendChanges {
			if !p.unchanged(r, v, put.Remote) {
				continue
			}
			r.path.delete(put.Body)
			edit(r.id, r.Path, "is the same as the value Azure has, so the update omits it")
			continue
		}
		r.path.delete(put.Body)
		edit(r.id, r.Path, "is sent only on create, so the update omits it")
	}
	if put.Remote == nil {
		return edits
	}
	for _, r := range p.remoteEdits(put.Body, put.Owned, skip) {
		v := lookupValue(put.Remote, r.path)
		if v == nil {
			continue
		}
		switch r.kind {
		case KindClearOnRemove:
			r.path.set(put.Body, nil)
			edit(r.id, r.Path, "was removed from the configuration, so the update sends null to clear it")
		case KindPreserveChildren:
			if put.Writable != nil {
				doc := map[string]any{}
				r.path.set(doc, v)
				v = lookupValue(put.Writable(doc), r.path)
				if v == nil {
					continue
				}
			}
			r.path.set(put.Body, v)
			edit(r.id, r.Path, "was omitted, so the update resends the value Azure has")
		default:
			r.path.set(put.Body, v)
			edit(r.id, r.Path, "was omitted, so the update resends the value Azure has, which the API requires")
		}
	}
	return edits
}

// PlannedEdits returns the request edits PreparePut is expected to make for
// the planned document, as warning findings for the plan: it cannot see the
// values Azure has, so it reports the edits that copy or clear them, and the
// omission of a SendChanges value, whenever their condition on the planned
// document holds. owned is as Put.Owned; skip as for PreparePut.
func (p *Plugin) PlannedEdits(planned map[string]any, update bool, owned []string, skip func(id string) bool) []Finding {
	var out []Finding
	add := func(id, raw, message string) {
		out = append(out, Finding{Rule: id, Path: raw, Message: message, Severity: Warning})
	}
	if !update {
		s := scope{doc: planned, fallback: p.fallback(Diff{})}
		for _, r := range p.requiredOnCreate {
			if skipped(skip, r.id) || !absent(planned, r.path) {
				continue
			}
			if holds, known := r.When.holds(s); known && holds {
				add(r.id, r.Path, fmt.Sprintf("is omitted, so the create request sends %s, which the API requires", display(r.Value)))
			}
		}
		return out
	}
	for _, r := range p.omitOnUpdate {
		v := lookupValue(planned, r.path)
		switch {
		case skipped(skip, r.id):
		case explicitNull(planned, r.path):
			add(r.id, r.Path, "is null, so the update request omits it")
		case v == nil || IsUnknown(v):
		case r.SendChanges:
			add(r.id, r.Path, "is sent on update only when it differs from the value Azure has, so the update request omits it unless it changes")
		default:
			add(r.id, r.Path, "is sent only on create, so the update request omits it")
		}
	}
	for _, r := range p.remoteEdits(planned, owned, skip) {
		switch r.kind {
		case KindClearOnRemove:
			add(r.id, r.Path, "was removed from the configuration, so the update request sends null to clear the value Azure has")
		case KindPreserveChildren:
			add(r.id, r.Path, "is omitted, so the update request resends the value Azure has, keeping it")
		default:
			add(r.id, r.Path, "is omitted, so the update request resends the value Azure has, which the API requires")
		}
	}
	return out
}

// OwnedPaths returns the ClearOnRemove paths body sets, for azapi_resource to
// keep after a successful create or update and pass as Put.Owned next time.
// Only a value the configuration set can later be cleared by removing it: a
// value set outside Terraform, or brought in by import, is never cleared.
func (p *Plugin) OwnedPaths(body map[string]any) []string {
	var out []string
	for _, r := range p.clearOnRemove {
		if !absent(body, r.path) {
			out = append(out, r.Path)
		}
	}
	return out
}
