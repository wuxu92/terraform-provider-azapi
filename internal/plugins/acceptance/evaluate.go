package acceptance

import (
	"encoding/json"
	"reflect"
	"strings"
	"time"

	"github.com/Azure/terraform-provider-azapi/internal/azure"
	aztypes "github.com/Azure/terraform-provider-azapi/internal/azure/types"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/services/dynamic"
	"github.com/Azure/terraform-provider-azapi/utils"
)

// evaluation is what azapi_resource does with one plan, offline.
type evaluation struct {
	findings []plugins.Finding
	// enforced reports whether Error findings fail the plan.
	enforced bool
	// invalid reports whether the embedded schema validation fails the
	// configuration, so Terraform stops before the plan: findings has the
	// schema findings only.
	invalid bool
	// planReplace are the replacements the plan returns, and replace those
	// azapi_resource plans: only for an update that changes the body.
	planReplace, replace []plugins.Finding
	// edits are the request edits the plan reports.
	edits []plugins.Finding
	// put are the edits PreparePut makes to the request, and sent the
	// request body it leaves; nil when no request is sent, as when an
	// enforced error fails the plan.
	put  []plugins.Finding
	sent map[string]any
	// changed reports whether an update changes the body.
	changed bool
}

func (e evaluation) errors() []plugins.Finding {
	var out []plugins.Finding
	for _, f := range e.findings {
		if f.Severity == plugins.Error {
			out = append(out, f)
		}
	}
	return out
}

// fails reports whether the plan fails: an enforced error.
func (e evaluation) fails() bool {
	return e.enforced && len(e.errors()) != 0
}

// evaluate plans req with the toggle with.
func (rp *replay) evaluate(with toggle, req planRequest) evaluation {
	return evaluate(rp.p, rp.version, with, req, rp.c.Offline == OnlineCase, rp.on())
}

// evaluate plans req with the toggle with against p, the compiled plugin for
// version, as azapi_resource does: the embedded schema validation, which
// stops before the plan, then plugins.Active.Plan, which azapi_resource's
// ModifyPlan calls too, then the request. creator is the toggle that created
// from. schema adds the embedded schema validation; offline cases model
// remote states no live configuration produces, which the schema need not
// accept.
func evaluate(p *plugins.Plugin, version string, with toggle, req planRequest, schema bool, creator toggle) evaluation {
	a := plugins.Activate(p, version, with.policy(p.Type), with.resourceMode())
	if a == nil {
		return evaluation{}
	}
	e := evaluation{enforced: a.Enforced()}
	def, _ := azure.GetResourceDefinition(p.Type, version)
	if !with.noSchema && schema {
		e.findings = schemaFindings(def, req.to)
		e.invalid = len(e.findings) != 0
		if e.invalid && !req.throughInvalid {
			return e
		}
	}
	update := req.from != nil
	in := plugins.PlanInput{
		Planned:    req.to,
		Ignored:    with.ignore,
		Sends:      true,
		Validate:   !with.noSchema,
		Definition: def,
		Date:       time.Now().UTC().Format(time.DateOnly),
	}
	if update {
		in.Prior = req.from
		if !req.noRemote {
			in.Remote = p.RemoteDocument(plugins.Copy(req.remoteBody()))
		}
		if created := plugins.Activate(p, version, creator.policy(p.Type), plugins.ModeFull); created != nil {
			in.Owned = created.OwnedPaths(req.from)
		}
		planned := plugins.WithoutIgnoredPaths(req.to, req.from, with.ignore)
		e.changed = !reflect.DeepEqual(normalize(req.from), normalize(planned))
		in.Sends = e.changed
	}
	out := a.Plan(in)
	e.findings = append(e.findings, out.Findings...)
	e.planReplace, e.replace = out.Replace, out.Replace
	e.edits = out.Edits
	if !in.Sends || len(out.Replace) != 0 || (e.fails() && !req.throughInvalid) {
		return e
	}
	planned := req.to
	if update {
		planned = plugins.WithoutIgnoredPaths(planned, req.from, with.ignore)
	}
	put := &plugins.Put{Body: plugins.Copy(planned).(map[string]any), Update: update, Owned: in.Owned}
	if update && a.PutNeedsRemote(put.Body, in.Owned) {
		put.Remote = plugins.Copy(req.remoteBody()).(map[string]any)
	}
	e.put = a.PreparePut(put)
	e.sent = put.Body
	return e
}

// schemaFindings are the errors azapi_resource's embedded schema validation
// reports for doc, as findings of the pseudo rule "schema".
func schemaFindings(def *aztypes.ResourceType, doc map[string]any) []plugins.Finding {
	if def == nil {
		return nil
	}
	b, err := json.Marshal(withoutUnknown(doc))
	if err != nil {
		return []plugins.Finding{{Rule: "schema", Severity: plugins.Error, Message: err.Error()}}
	}
	value, err := dynamic.FromJSONImplied(b)
	if err != nil {
		return []plugins.Finding{{Rule: "schema", Severity: plugins.Error, Message: err.Error()}}
	}
	var out []plugins.Finding
	for _, err := range def.Validate(value.UnderlyingValue(), "") {
		if msg := err.Error(); !strings.Contains(msg, "`location` is required") && !strings.Contains(msg, "`tags` is required") {
			out = append(out, plugins.Finding{Rule: "schema", Severity: plugins.Error, Message: "embedded schema validation: " + msg})
		}
	}
	return out
}

// drifts reports whether the body Azure returns, remote applied to body, or
// to written when it is set, shows a difference from body with the toggle
// with.
func (rp *replay) drifts(with toggle, written, body M, remote []RemoteCheck) (bool, error) {
	config := rp.s.requestBody(body)
	returned := plugins.Copy(config).(map[string]any)
	if written != nil {
		returned = rp.s.requestBody(written)
	}
	for _, rc := range remote {
		if err := rc.apply(returned); err != nil {
			return false, err
		}
	}
	option := utils.UpdateJsonOption{IgnoreMissingProperty: true}
	if a := plugins.Activate(rp.p, rp.version, with.policy(rp.p.Type), with.resourceMode()); a != nil && a.Runs(plugins.EffectDrift) {
		if a.HasEquivalent() {
			option.Equivalent = a.Equivalent
		}
		if keys := a.ListKeys(); len(keys) != 0 {
			option.ListUniqueIdProperty = keys
		}
	}
	got := utils.UpdateObject(plugins.Copy(config), returned, option)
	return !reflect.DeepEqual(normalize(got), normalize(config)), nil
}
