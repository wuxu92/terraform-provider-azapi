package acceptance

import (
	"reflect"
	"slices"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// edges plans the generated edge variants of req, whose plan with every rule
// on is got. The variants of a rule's value plan on past validation errors,
// so that a property the schema requires is checked too, and set every
// element of an array the rule's path goes through:
//
//   - each rule's value unknown until apply: the rule reports nothing and
//     plans no request edit, as it cannot tell yet (it may plan a
//     replacement: the value may change);
//   - each rule's value removed from to, or null: the rule reports nothing
//     and plans no replacement, as removing a property is how a
//     configuration stops managing it; only a transition may warn, e.g. that
//     Azure keeps the value. The request of a request rule is the same for
//     null as for the value removed;
//   - an update without the remote values azapi_resource keeps, as for a
//     resource created before the plugin: no finding, replacement or request
//     edit the update with them does not have. A null prior without them
//     never replaces, so the request edits are compared only when the update
//     with them is in place;
//   - the change planned again once applied, from to to to: no finding of
//     the case's rules that creating to does not report either, and nothing
//     replaces. azapi_resource plans no request edit for a body that does not
//     change, and neither does evaluate.
func (rp *replay) edges(req planRequest, got evaluation) {
	for _, id := range rp.c.Rules {
		info, ok := rp.info(id)
		if !ok || info.Path == "" {
			continue
		}
		at := info.Path
		if !slices.ContainsFunc(valuesAt(req.to, at), func(v any) bool { return v != nil && !plugins.IsUnknown(v) }) {
			continue
		}
		variant := func(edit func(obj map[string]any, key string)) evaluation {
			to := plugins.Copy(req.to).(map[string]any)
			eachAt(to, at, func(obj map[string]any, key string) {
				if _, ok := obj[key]; ok {
					edit(obj, key)
				}
			})
			return rp.evaluate(rp.on(), planRequest{from: req.from, to: to, throughInvalid: true})
		}
		unknown := variant(func(obj map[string]any, key string) { obj[key] = plugins.Unknown })
		if fs := append(ruleFindings(unknown.findings, id), ruleFindings(unknown.edits, id)...); len(fs) != 0 {
			rp.fail("with %s unknown until apply, rule %s reports %s", at, id, listFindings(fs))
		}
		var sent []map[string]any
		for _, how := range []string{"removed from", "null in"} {
			e := variant(func(obj map[string]any, key string) {
				if how == "null in" {
					obj[key] = nil
				} else {
					delete(obj, key)
				}
			})
			fs := ruleFindings(e.findings, id)
			if info.Kind == plugins.KindTransition {
				fs = ruleFindings(e.errors(), id)
			}
			if fs = append(fs, ruleFindings(e.planReplace, id)...); len(fs) != 0 {
				rp.fail("with %s %s to, rule %s reports %s", at, how, id, listFindings(fs))
			}
			sent = append(sent, e.sent)
		}
		if info.Effect == plugins.EffectRequest && !reflect.DeepEqual(normalize(sent[0]), normalize(sent[1])) {
			rp.fail("with %s null in to, rule %s sends %s; with it removed, %s", at, id, jsonString(sent[1]), jsonString(sent[0]))
		}
	}
	if req.from == nil {
		return
	}
	bare := rp.evaluate(rp.on(), planRequest{from: req.from, to: req.to, noRemote: true})
	extras := map[string][]plugins.Finding{
		"reports":  newFindings(bare.findings, got.findings),
		"replaces": newFindings(bare.planReplace, got.planReplace),
	}
	if len(got.replace) == 0 {
		extras["edits the request"] = newFindings(bare.edits, got.edits)
	}
	for _, label := range []string{"reports", "replaces", "edits the request"} {
		if extra := extras[label]; len(extra) != 0 {
			rp.fail("without the remote values azapi_resource keeps, the update %s %s", label, listFindings(extra))
		}
	}
	same := rp.evaluate(rp.on(), planRequest{from: req.to, to: req.to})
	created := rp.evaluate(rp.on(), planRequest{to: req.to})
	var extra []plugins.Finding
	for _, id := range rp.c.Rules {
		extra = append(extra, newFindings(ruleFindings(same.findings, id), created.findings)...)
	}
	if len(extra) != 0 {
		rp.fail("planning to again once applied reports %s", listFindings(extra))
	}
	if len(same.planReplace) != 0 {
		rp.fail("planning to again once applied replaces: %s", listFindings(same.planReplace))
	}
}

// ruleFindings returns the findings of rule id in fs.
func ruleFindings(fs []plugins.Finding, id string) []plugins.Finding {
	return slices.DeleteFunc(slices.Clone(fs), func(f plugins.Finding) bool { return f.Rule != id })
}

// newFindings returns the findings of got that base does not have.
func newFindings(got, base []plugins.Finding) []plugins.Finding {
	var out []plugins.Finding
	for _, f := range got {
		if !slices.ContainsFunc(base, func(b plugins.Finding) bool {
			return b.Rule == f.Rule && b.Path == f.Path && b.Message == f.Message
		}) {
			out = append(out, f)
		}
	}
	return out
}
