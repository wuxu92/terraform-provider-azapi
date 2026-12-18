package acceptance

import (
	"slices"
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// edges plans the generated edge variants of req, whose plan with every rule
// on is got. The variants of a rule's value plan on past validation errors,
// so that a property the schema requires is checked too, and set every
// element of an array the rule's path goes through. For a request rule whose
// path to has no value at, e.g. one that edits an omitted property, they set
// it wherever its parent object is:
//
//   - each rule's value unknown until apply: the rule reports nothing and
//     plans no request edit it does not plan for the known value, as it
//     cannot tell yet (it may plan a replacement: the value may change);
//   - each rule's value removed from to, or null: the rule reports nothing
//     and plans no replacement, as removing a property is how a
//     configuration stops managing it; only a transition may warn, e.g. that
//     Azure keeps the value. The request of a request rule is the same for
//     null as for the value removed;
//   - for a path that ends in [], each element of the array unknown, and
//     each element null, which the rule treats as above;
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
		if info, ok := rp.info(id); ok && info.Path != "" {
			rp.valueEdges(req, got, info)
		}
	}
	if req.from == nil {
		return
	}
	bare := rp.evaluate(rp.on(), planRequest{from: req.from, to: req.to, remote: req.remote, noRemote: true})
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

// valueEdges plans the edge variants of the value of the rule info in req.to,
// whose plan is got.
func (rp *replay) valueEdges(req planRequest, got evaluation, info plugins.RuleInfo) {
	id := info.ID
	at, elements := strings.CutSuffix(info.Path, "[]")
	set := slices.ContainsFunc(valuesAt(req.to, at), func(v any) bool { return v != nil && !plugins.IsUnknown(v) })
	if !set && info.Effect != plugins.EffectRequest {
		// The rule may report the omission itself, e.g. a requirement that
		// the property be set.
		return
	}
	plan := func(edit func(obj map[string]any, key string)) evaluation {
		to := plugins.Copy(req.to).(map[string]any)
		eachAt(to, at, edit)
		return rp.evaluate(rp.on(), planRequest{from: req.from, to: to, remote: req.remote, throughInvalid: true})
	}
	// variant edits the values to has at the path, or with none, sets one
	// wherever the parent object is.
	variant := func(edit func(obj map[string]any, key string)) evaluation {
		return plan(func(obj map[string]any, key string) {
			if _, ok := obj[key]; ok || !set {
				edit(obj, key)
			}
		})
	}
	// each sets every element of the arrays at the path to v.
	each := func(v any) evaluation {
		return plan(func(obj map[string]any, key string) {
			list, _ := obj[key].([]any)
			for i := range list {
				list[i] = v
			}
		})
	}
	unknown := func(what string, e evaluation) {
		fs := ruleFindings(e.findings, id)
		if !hasRule(got.edits, id) {
			fs = append(fs, ruleFindings(e.edits, id)...)
		}
		if len(fs) != 0 {
			rp.fail("with %s unknown until apply, rule %s reports %s", what, id, listFindings(fs))
		}
	}
	gone := func(what string, e evaluation) {
		fs := ruleFindings(e.findings, id)
		if info.Kind == plugins.KindTransition {
			fs = ruleFindings(e.errors(), id)
		}
		if fs = append(fs, ruleFindings(e.planReplace, id)...); len(fs) != 0 {
			rp.fail("with %s, rule %s reports %s", what, id, listFindings(fs))
		}
	}
	unknown(at, variant(func(obj map[string]any, key string) { obj[key] = plugins.Unknown }))
	removed := variant(func(obj map[string]any, key string) { delete(obj, key) })
	null := variant(func(obj map[string]any, key string) { obj[key] = nil })
	gone(at+" removed from to", removed)
	gone(at+" null in to", null)
	if info.Effect == plugins.EffectRequest && !sameJSON(removed.sent, null.sent) {
		rp.fail("with %s null in to, rule %s sends %s; with it removed, %s", at, id, jsonString(null.sent), jsonString(removed.sent))
	}
	if elements && set {
		unknown("each element of "+at, each(plugins.Unknown))
		gone("each element of "+at+" null", each(nil))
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
