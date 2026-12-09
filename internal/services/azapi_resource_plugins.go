package services

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/catalog"
	"github.com/Azure/terraform-provider-azapi/internal/services/dynamic"
	"github.com/Azure/terraform-provider-azapi/utils"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// activePlugin returns the rules of the plugin for an azapi_resource `type`
// value ("<resource type>@<api version>") that run under the provider policy
// and the resource_plugin setting mode, or nil when none runs. An unknown or
// null mode is ModeInherit.
func (r *AzapiResource) activePlugin(typeValue string, mode types.String) *plugins.Active {
	if r.ProviderData == nil || !r.ProviderData.Features.ResourcePlugins.Enabled {
		return nil
	}
	resourceType, apiVersion, err := utils.GetAzureResourceTypeApiVersion(typeValue)
	if err != nil {
		return nil
	}
	m := plugins.ModeInherit
	if !mode.IsNull() && !mode.IsUnknown() {
		m = plugins.Mode(mode.ValueString())
	}
	return plugins.Activate(catalog.Registry.Lookup(resourceType, apiVersion), apiVersion, r.ProviderData.Features.ResourcePlugins, m)
}

// pluginDocument builds the ARM request document plugin rules address: body
// plus the resource name, and the location, tags and identity attributes when
// body has none, with plugins.Unknown for values not known yet. Properties
// sensitive sets and body lacks are plugins.Hidden. It reports false when body
// itself is unknown or not an object, since no path can be evaluated then.
func pluginDocument(model *AzapiResourceModel, body, sensitive types.Dynamic) (map[string]any, bool) {
	if body.IsUnknown() || body.IsUnderlyingValueUnknown() {
		return nil, false
	}
	doc := map[string]any{}
	if !body.IsNull() && !body.IsUnderlyingValueNull() {
		obj, ok := pluginValue(body.UnderlyingValue()).(map[string]any)
		if !ok {
			return nil, false
		}
		doc = obj
	}
	if hidden, ok := pluginValue(sensitive).(map[string]any); ok {
		mergeHidden(doc, hidden)
	}
	if v := pluginValue(model.Name); v != nil {
		doc["name"] = v
	}
	attributes := map[string]any{
		"location": pluginValue(model.Location),
		"tags":     pluginValue(model.Tags),
		"identity": pluginIdentity(model.Identity),
	}
	for key, v := range attributes {
		if _, set := doc[key]; !set && v != nil {
			doc[key] = v
		}
	}
	return doc, true
}

// mergeHidden marks every property of sensitive that doc lacks as Hidden,
// merging objects both have.
func mergeHidden(doc, sensitive map[string]any) {
	for key, v := range sensitive {
		if v == nil {
			continue
		}
		existing, set := doc[key]
		switch {
		case !set || existing == nil:
			doc[key] = plugins.Hidden
		default:
			a, okA := existing.(map[string]any)
			b, okB := v.(map[string]any)
			if okA && okB {
				mergeHidden(a, b)
			}
		}
	}
}

// pluginIdentity converts the identity attribute to its ARM shape, as
// expandBody sends it: {"type": …, "userAssignedIdentities": {<id>: {}}}.
func pluginIdentity(v types.List) any {
	if v.IsUnknown() {
		return plugins.Unknown
	}
	if len(v.Elements()) == 0 {
		return nil
	}
	model, ok := pluginValue(v.Elements()[0]).(map[string]any)
	if !ok {
		return plugins.Unknown
	}
	out := map[string]any{"type": model["type"]}
	switch ids := model["identity_ids"].(type) {
	case []any:
		if len(ids) == 0 {
			break
		}
		identities := make(map[string]any, len(ids))
		for _, id := range ids {
			s, ok := id.(string)
			if !ok {
				out["userAssignedIdentities"] = plugins.Unknown
				return out
			}
			identities[s] = map[string]any{}
		}
		out["userAssignedIdentities"] = identities
	default:
		if plugins.IsUnknown(ids) {
			out["userAssignedIdentities"] = plugins.Unknown
		}
	}
	return out
}

// pluginValue converts a Terraform value to its encoding/json shape.
func pluginValue(v attr.Value) any {
	if v == nil || v.IsNull() {
		return nil
	}
	if v.IsUnknown() {
		return plugins.Unknown
	}
	switch v := v.(type) {
	case types.Dynamic:
		return pluginValue(v.UnderlyingValue())
	case types.String:
		return v.ValueString()
	case types.Bool:
		return v.ValueBool()
	case types.Number:
		f, _ := v.ValueBigFloat().Float64()
		return f
	case types.Int64:
		return float64(v.ValueInt64())
	case types.Float64:
		return v.ValueFloat64()
	case types.List:
		return pluginList(v.Elements())
	case types.Set:
		return pluginList(v.Elements())
	case types.Tuple:
		return pluginList(v.Elements())
	case types.Map:
		return pluginObject(v.Elements())
	case types.Object:
		return pluginObject(v.Attributes())
	}
	return nil
}

func pluginList(elements []attr.Value) []any {
	out := make([]any, len(elements))
	for i, element := range elements {
		out[i] = pluginValue(element)
	}
	return out
}

func pluginObject(attributes map[string]attr.Value) map[string]any {
	out := make(map[string]any, len(attributes))
	for key, value := range attributes {
		out[key] = pluginValue(value)
	}
	return out
}

// withoutIgnoredPaths returns planned with the value at each ignore_body_changes
// path replaced by the prior value, so ignored properties never decide a
// plan-time outcome, whether or not the rest of the body is known.
func withoutIgnoredPaths(planned, prior map[string]any, ignored []string) map[string]any {
	for _, p := range ignored {
		if v, _ := plugins.Value(prior, p); v != nil {
			plugins.Set(planned, p, v)
		} else {
			plugins.Delete(planned, p)
		}
	}
	return planned
}

// pluginPlanDiff applies the plan-time rules of a to the planned resource.
// Replacements and request edits are reported only when a request will be
// sent: on create, or on an update whose body or type changes. So changing
// resource_plugin alone never replaces the resource, and a plan without
// changes stays quiet.
func pluginPlanDiff(ctx context.Context, diags *diag.Diagnostics, requiresReplace *path.Paths, private PrivateData, a *plugins.Active, config, plan, state *AzapiResourceModel, ignored []string) {
	addPluginFindings(diags, a, a.Unsupported())
	addPluginFindings(diags, a, a.Denied())
	planned, ok := pluginDocument(plan, plan.Body, config.SensitiveBody)
	if !ok {
		return
	}
	d := plugins.Diff{Planned: planned, Date: time.Now().UTC().Format(time.DateOnly)}
	var owned []string
	if state != nil {
		d.Prior, _ = pluginDocument(state, state.Body, types.DynamicNull())
		d.Planned = withoutIgnoredPaths(d.Planned, d.Prior, ignored)
		remote, ds := pluginRemote(ctx, private, a.Plugin())
		owned, _ = pluginOwned(ctx, private)
		if diags.Append(ds...); diags.HasError() {
			return
		}
		d.Remote = remote
	}
	result := a.PlanDiff(d)
	addPluginFindings(diags, a, result.Findings)
	if state != nil && plan.Type.Equal(state.Type) && dynamic.SemanticallyEqual(plan.Body, state.Body) {
		return
	}
	if state != nil && len(result.Replace) != 0 {
		addPluginReplacements(diags, requiresReplace, a, result.Replace)
		return
	}
	addPluginEdits(diags, a, a.PlannedEdits(d.Planned, state != nil, owned))
}

// addPluginFindings reports findings one diagnostic per attribute and kind:
// Error findings as errors when the plugin is enforced for the resource's API
// version and as warnings otherwise, Warning findings as warnings.
func addPluginFindings(diags *diag.Diagnostics, a *plugins.Active, findings []plugins.Finding) {
	type group struct {
		attribute string
		severity  plugins.Severity
	}
	var groups []group
	byGroup := make(map[group][]plugins.Finding)
	for _, f := range findings {
		g := group{attribute: pluginAttribute(f.Path), severity: f.Severity}
		if _, seen := byGroup[g]; !seen {
			groups = append(groups, g)
		}
		byGroup[g] = append(byGroup[g], f)
	}
	for _, g := range groups {
		detail := pluginDetail(a, byGroup[g])
		switch {
		case g.severity == plugins.Warning:
			diags.AddAttributeWarning(path.Root(g.attribute), "Configuration warning", detail)
		case a.Enforced():
			diags.AddAttributeError(path.Root(g.attribute), "Invalid configuration", detail)
		default:
			diags.AddAttributeWarning(path.Root(g.attribute), "Configuration may be rejected by Azure",
				detail+" The plugin is not verified for this API version, so the plan continues.")
		}
	}
}

// addPluginReplacements plans replacement and names the deciding paths: body
// is one attribute, so Terraform alone would only show that body forces
// replacement.
func addPluginReplacements(diags *diag.Diagnostics, requiresReplace *path.Paths, a *plugins.Active, replace []plugins.Finding) {
	if len(replace) == 0 {
		return
	}
	requiresReplace.Append(path.Root("body"))
	diags.AddAttributeWarning(path.Root("body"), "Resource replacement planned", pluginDetail(a, replace))
}

// addPluginEdits reports the request edits the plugin is expected to make, so
// the plan shows what the request sends beyond body.
func addPluginEdits(diags *diag.Diagnostics, a *plugins.Active, edits []plugins.Finding) {
	if len(edits) == 0 {
		return
	}
	diags.AddAttributeWarning(path.Root("body"), "Request adjusted by resource plugin", pluginDetail(a, edits))
}

func pluginDetail(a *plugins.Active, findings []plugins.Finding) string {
	var b strings.Builder
	for _, f := range findings {
		if len(findings) > 1 {
			b.WriteString("- ")
		}
		fmt.Fprintf(&b, "`%s` %s.", f.Path, f.Message)
		if f.Rule != "" {
			fmt.Fprintf(&b, " (rule `%s`)", f.Rule)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "\nReported by the azapi resource plugin for %s.", a.Plugin().Type)
	return b.String()
}

const (
	pkPluginRemote = "plugin_remote"
	pkPluginOwned  = "plugin_owned"
)

// pluginSnapshot is the private state setPluginRemote keeps: the remote values
// the rules of the plugin revision read.
type pluginSnapshot struct {
	Revision string         `json:"revision"`
	Values   map[string]any `json:"values"`
}

// setPluginRemote keeps the remote values of responseBody, the resource as GET
// returns it, that the rules of a read, in private state for the next plan. It
// clears them when a is nil, so values kept while plugins ran never outlive
// them.
func setPluginRemote(ctx context.Context, d PrivateData, a *plugins.Active, responseBody any) diag.Diagnostics {
	if a == nil {
		return d.SetKey(ctx, pkPluginRemote, nil)
	}
	values := a.Plugin().RemoteDocument(responseBody)
	if values == nil {
		return d.SetKey(ctx, pkPluginRemote, nil)
	}
	b, err := json.Marshal(pluginSnapshot{Revision: a.Plugin().Revision(), Values: values})
	if err != nil {
		var diags diag.Diagnostics
		diags.AddError(`Error marshaling "plugin_remote" private data`, err.Error())
		return diags
	}
	return d.SetKey(ctx, pkPluginRemote, b)
}

// pluginRemote returns the remote values setPluginRemote kept for p, for
// Diff.Remote, or nil when none were kept for the current revision of p.
func pluginRemote(ctx context.Context, d PrivateData, p *plugins.Plugin) (map[string]any, diag.Diagnostics) {
	b, diags := d.GetKey(ctx, pkPluginRemote)
	if diags.HasError() || len(b) == 0 {
		return nil, diags
	}
	var snapshot pluginSnapshot
	if err := json.Unmarshal(b, &snapshot); err != nil || snapshot.Revision != p.Revision() {
		// A snapshot of an earlier revision or format is unavailable.
		return nil, diags
	}
	return snapshot.Values, diags
}

// setPluginOwned records the ClearOnRemove paths the configuration set when
// the resource was created or updated: the only values an update may later
// clear. It clears the record when a is nil.
func setPluginOwned(ctx context.Context, d PrivateData, a *plugins.Active, body map[string]any) diag.Diagnostics {
	var owned []string
	if a != nil {
		owned = a.OwnedPaths(body)
	}
	if len(owned) == 0 {
		return d.SetKey(ctx, pkPluginOwned, nil)
	}
	b, err := json.Marshal(owned)
	if err != nil {
		var diags diag.Diagnostics
		diags.AddError(`Error marshaling "plugin_owned" private data`, err.Error())
		return diags
	}
	return d.SetKey(ctx, pkPluginOwned, b)
}

// pluginOwned returns the paths setPluginOwned recorded.
func pluginOwned(ctx context.Context, d PrivateData) ([]string, diag.Diagnostics) {
	b, diags := d.GetKey(ctx, pkPluginOwned)
	if diags.HasError() || len(b) == 0 {
		return nil, diags
	}
	var owned []string
	if err := json.Unmarshal(b, &owned); err != nil {
		return nil, diags
	}
	return owned, diags
}

// pluginClearsOnUpdate reports whether the update the plan would send clears a
// value Azure has (see Plugin.ClearsOnUpdate), so the no-op check must keep it.
func pluginClearsOnUpdate(ctx context.Context, d PrivateData, a *plugins.Active, configBody map[string]any, remote any) (bool, diag.Diagnostics) {
	if a == nil {
		return false, nil
	}
	remoteDoc, ok := remote.(map[string]any)
	if !ok {
		return false, nil
	}
	owned, diags := pluginOwned(ctx, d)
	if diags.HasError() || len(owned) == 0 {
		return false, diags
	}
	return a.ClearsOnUpdate(configBody, remoteDoc, owned), diags
}

// withPluginDrift adds the drift rules of a to option, which shapes the remote
// body like the configured one. list_unique_id_property entries win over the
// plugin's list keys.
func withPluginDrift(option utils.UpdateJsonOption, a *plugins.Active) utils.UpdateJsonOption {
	if a == nil || !a.Runs(plugins.EffectDrift) {
		return option
	}
	if a.HasEquivalent() {
		option.Equivalent = a.Equivalent
	}
	if keys := a.ListKeys(); len(keys) != 0 {
		for k, v := range option.ListUniqueIdProperty {
			keys[k] = v
		}
		option.ListUniqueIdProperty = keys
	}
	return option
}

// setPluginPrivate keeps, after a create or update, the remote values the
// rules of a read from responseBody and the ClearOnRemove paths the
// configuration set, for the next plan and update.
func setPluginPrivate(ctx context.Context, d PrivateData, a *plugins.Active, config, plan *AzapiResourceModel, responseBody any) diag.Diagnostics {
	diags := setPluginRemote(ctx, d, a, responseBody)
	var configured map[string]any
	if a != nil {
		configured, _ = pluginDocument(plan, plan.Body, config.SensitiveBody)
	}
	diags.Append(setPluginOwned(ctx, d, a, configured)...)
	return diags
}

// pluginAttribute returns the azapi_resource attribute an ARM path lives in;
// "type" is the path of findings about the resource type itself.
func pluginAttribute(armPath string) string {
	switch armPath {
	case "name", "location", "type", "resource_plugin":
		return armPath
	}
	return "body"
}
