package plugins

import (
	aztypes "github.com/Azure/terraform-provider-azapi/internal/azure/types"
)

// PlanInput is what azapi_resource knows about a resource when it plans it.
type PlanInput struct {
	// Planned is the document the request would send: the configured body,
	// type and attributes, not the state body a no-op plan keeps.
	Planned map[string]any
	// Prior is the state document; nil when the resource is being created.
	Prior map[string]any
	// Remote is as Diff.Remote.
	Remote map[string]any
	// Ignored lists the ignore_body_changes paths. On update, the planned
	// value at each is replaced by the prior one, as the update sends the
	// value Azure has.
	Ignored []string
	// Owned is as Put.Owned.
	Owned []string
	// Sends reports whether the plan sends a request: on create, and on an
	// update whose request changes. A plan that sends none reports only the
	// Unsupported and Denied findings, so a plan without changes stays quiet
	// and changing resource_plugin alone never replaces the resource.
	Sends bool
	// Validate runs the Validate and Deprecated rules, as
	// schema_validation_enabled does.
	Validate bool
	// Definition is the bicep definition of the API version, for
	// KnownValues; nil skips KnownValues.
	Definition *aztypes.ResourceType
	// Date is as Diff.Date.
	Date string
}

// PlanOutcome is what the rules that run decide for a plan.
type PlanOutcome struct {
	// Findings are reported as diagnostics: Error findings fail the plan
	// when the plugin is enforced (see Active.Enforced).
	Findings []Finding
	// Replace lists the changes that replace the resource; only on update.
	Replace []Finding
	// Edits lists the request edits PreparePut is expected to make; empty
	// when the resource is replaced.
	Edits []Finding
}

// Plan applies the rules of a to a planned resource. azapi_resource and the
// acceptance harness both plan through it, so the harness checks what the
// provider decides.
func (a *Active) Plan(in PlanInput) PlanOutcome {
	var out PlanOutcome
	out.Findings = append(out.Findings, a.Unsupported()...)
	out.Findings = append(out.Findings, a.Denied()...)
	if !in.Sends || in.Planned == nil {
		return out
	}
	planned := in.Planned
	update := in.Prior != nil
	if update {
		planned = WithoutIgnoredPaths(planned, in.Prior, in.Ignored)
	}
	if in.Validate {
		out.Findings = append(out.Findings, a.Validate(planned, in.Definition)...)
	}
	result := a.PlanDiff(Diff{Prior: in.Prior, Planned: planned, Remote: in.Remote, Date: in.Date, Ignored: in.Ignored})
	out.Findings = append(out.Findings, result.Findings...)
	if update && len(result.Replace) != 0 {
		out.Replace = result.Replace
		return out
	}
	out.Edits = a.PlannedEdits(planned, update, in.Owned)
	return out
}
