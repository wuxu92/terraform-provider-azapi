package services

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/catalog"
	"github.com/Azure/terraform-provider-azapi/utils"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// resourcePlugin returns the plugin for an azapi_resource `type` value
// ("<resource type>@<api version>"), or nil when the provider does not enable
// resource plugins or none covers the type and version.
func (r *AzapiResource) resourcePlugin(typeValue string) *plugins.Plugin {
	if r.ProviderData == nil || !r.ProviderData.Features.EnableResourcePlugins {
		return nil
	}
	resourceType, apiVersion, err := utils.GetAzureResourceTypeApiVersion(typeValue)
	if err != nil {
		return nil
	}
	return catalog.Registry.Lookup(resourceType, apiVersion)
}

// pluginDocument builds the ARM request document plugin rules address: body
// plus the resource name, and the location, tags and identity attributes when
// body has none, with plugins.Unknown for values not known yet. It reports
// false when body itself is unknown or not an object, since no path can be
// evaluated then.
func pluginDocument(model *AzapiResourceModel, body types.Dynamic) (map[string]any, bool) {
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

// addPluginFindings reports findings one diagnostic per attribute and kind:
// Error findings as errors when the plugin is enforced and as warnings when it
// is advisory, Warning findings as warnings.
func addPluginFindings(diags *diag.Diagnostics, p *plugins.Plugin, findings []plugins.Finding) {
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
		detail := pluginDetail(p, byGroup[g])
		switch {
		case g.severity == plugins.Warning:
			diags.AddAttributeWarning(path.Root(g.attribute), "Configuration warning", detail)
		case p.Enforce:
			diags.AddAttributeError(path.Root(g.attribute), "Invalid configuration", detail)
		default:
			diags.AddAttributeWarning(path.Root(g.attribute), "Configuration may be rejected by Azure",
				detail+" The plugin is advisory for this type, so the plan continues.")
		}
	}
}

// addPluginReplacements plans replacement when the plugin is enforced and
// names the deciding paths either way: body is one attribute, so Terraform
// alone would only show that body forces replacement.
func addPluginReplacements(diags *diag.Diagnostics, requiresReplace *path.Paths, p *plugins.Plugin, replace []plugins.Finding) {
	if len(replace) == 0 {
		return
	}
	detail := pluginDetail(p, replace)
	if p.Enforce {
		requiresReplace.Append(path.Root("body"))
		diags.AddAttributeWarning(path.Root("body"), "Resource replacement planned", detail)
		return
	}
	diags.AddAttributeWarning(path.Root("body"), "Resource replacement required",
		detail+" The plugin is advisory for this type, so replacement is not planned and Azure may reject the update.")
}

func pluginDetail(p *plugins.Plugin, findings []plugins.Finding) string {
	var b strings.Builder
	for _, f := range findings {
		if len(findings) > 1 {
			b.WriteString("- ")
		}
		fmt.Fprintf(&b, "`%s` %s.\n", f.Path, f.Message)
	}
	fmt.Fprintf(&b, "\nReported by the azapi resource plugin for %s.", p.Type)
	return b.String()
}

const pkPluginRemote = "plugin_remote"

// setPluginRemote keeps the plugin's RemotePaths values of responseBody, the
// resource as GET returns it, in private state for the next plan.
func setPluginRemote(ctx context.Context, d PrivateData, p *plugins.Plugin, responseBody any) diag.Diagnostics {
	if p == nil {
		return nil
	}
	doc := p.RemoteDocument(responseBody)
	if doc == nil {
		return d.SetKey(ctx, pkPluginRemote, nil)
	}
	b, err := json.Marshal(doc)
	if err != nil {
		var diags diag.Diagnostics
		diags.AddError(`Error marshaling "plugin_remote" private data`, err.Error())
		return diags
	}
	return d.SetKey(ctx, pkPluginRemote, b)
}

// pluginRemote returns the remote values setPluginRemote kept, for Diff.Remote.
func pluginRemote(ctx context.Context, d PrivateData) (map[string]any, diag.Diagnostics) {
	b, diags := d.GetKey(ctx, pkPluginRemote)
	if diags.HasError() || len(b) == 0 {
		return nil, diags
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		diags.AddError(`Invalid "plugin_remote" private data`, err.Error())
	}
	return doc, diags
}

// withPluginDrift adds the plugin's list keys and equivalences to option, which
// shapes the remote body like the configured one. list_unique_id_property
// entries win over the plugin's list keys.
func withPluginDrift(option utils.UpdateJsonOption, p *plugins.Plugin) utils.UpdateJsonOption {
	if p == nil {
		return option
	}
	option.Equivalent = p.Equivalent
	if keys := p.ListKeys(); len(keys) != 0 {
		merged := maps.Clone(keys)
		maps.Copy(merged, option.ListUniqueIdProperty)
		option.ListUniqueIdProperty = merged
	}
	return option
}

// pluginAttribute returns the azapi_resource attribute an ARM path lives in.
func pluginAttribute(armPath string) string {
	switch armPath {
	case "name", "location":
		return armPath
	}
	return "body"
}
