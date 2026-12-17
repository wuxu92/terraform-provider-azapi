package acceptance

import (
	"encoding/json"
	"reflect"
	"slices"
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
	// invalid reports whether validation fails the configuration, so
	// Terraform stops before the plan: findings has the validation findings
	// only, e.g. not the warning Denied returns.
	invalid bool
	// planReplace are the replacements PlanDiff returns, and replace those
	// azapi_resource plans: only for an update that changes the body.
	planReplace, replace []plugins.Finding
	// edits are the request edits the plan reports.
	edits []plugins.Finding
	// put are the edits PreparePut makes to the request, and sent the
	// request body it leaves; nil when no request is sent.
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

// evaluate plans req with the toggle with.
func (rp *replay) evaluate(with toggle, req planRequest) evaluation {
	return evaluate(rp.p, rp.version, with, req, rp.c.Offline == OnlineCase, rp.on())
}

// evaluate plans req with the toggle with against p, the compiled plugin for
// version, in the order azapi_resource does: validation, which stops the
// plan on an error, then the plan and the request. creator is the toggle
// that created from. schema adds the embedded schema validation
// azapi_resource runs before the plugin; offline cases model remote states no
// live configuration produces, which the schema need not accept.
func evaluate(p *plugins.Plugin, version string, with toggle, req planRequest, schema bool, creator toggle) evaluation {
	a := plugins.Activate(p, version, with.policy(p.Type), with.resourceMode())
	if a == nil {
		return evaluation{}
	}
	e := evaluation{enforced: a.Enforced()}
	planned := req.to
	if !with.noSchema {
		def, _ := azure.GetResourceDefinition(p.Type, version)
		if schema {
			e.findings = append(e.findings, schemaFindings(def, planned)...)
		}
		validated := a.Validate(planned, def)
		e.findings = append(e.findings, validated...)
		e.invalid = len(e.findings) != len(validated) || (e.enforced && slices.ContainsFunc(validated, func(f plugins.Finding) bool {
			return f.Severity == plugins.Error
		}))
		if e.invalid && !req.throughInvalid {
			return e
		}
	}
	e.findings = append(e.findings, a.Unsupported()...)
	e.findings = append(e.findings, a.Denied()...)
	if req.from != nil {
		planned = plugins.WithoutIgnoredPaths(planned, req.from, with.ignore)
	}
	diff := plugins.Diff{Planned: planned, Date: time.Now().UTC().Format(time.DateOnly)}
	var owned []string
	update := req.from != nil
	if update {
		diff.Prior = req.from
		if !req.noRemote {
			diff.Remote = p.RemoteDocument(plugins.Copy(req.remoteBody()))
		}
		if created := plugins.Activate(p, version, creator.policy(p.Type), plugins.ModeFull); created != nil {
			owned = created.OwnedPaths(req.from)
		}
	}
	result := a.PlanDiff(diff)
	e.findings = append(e.findings, result.Findings...)
	e.planReplace = result.Replace
	if update {
		e.changed = !reflect.DeepEqual(normalize(req.from), normalize(planned))
		if !e.changed {
			return e
		}
		if len(result.Replace) != 0 {
			e.replace = result.Replace
			return e
		}
	}
	e.edits = a.PlannedEdits(plugins.Copy(planned).(map[string]any), update, owned)
	put := &plugins.Put{Body: plugins.Copy(planned).(map[string]any), Update: update, Owned: owned}
	if update && a.PutNeedsRemote(put.Body, owned) {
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
