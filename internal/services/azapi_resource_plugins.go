package services

import (
	"fmt"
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
// plus the resource name and location, with plugins.Unknown for values not
// known yet. It reports false when body itself is unknown or not an object,
// since no path can be evaluated then.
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
	if v, ok := pluginString(model.Name); ok {
		doc["name"] = v
	}
	if _, set := doc["location"]; !set {
		if v, ok := pluginString(model.Location); ok {
			doc["location"] = v
		}
	}
	return doc, true
}

func pluginString(v types.String) (any, bool) {
	switch {
	case v.IsUnknown():
		return plugins.Unknown, true
	case v.IsNull():
		return nil, false
	}
	return v.ValueString(), true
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

// addPluginFindings reports findings as errors when the plugin is enforced and
// as warnings when it is advisory, one diagnostic per attribute.
func addPluginFindings(diags *diag.Diagnostics, p *plugins.Plugin, findings []plugins.Finding) {
	var attributes []string
	byAttribute := make(map[string][]plugins.Finding)
	for _, f := range findings {
		attribute := pluginAttribute(f.Path)
		if _, seen := byAttribute[attribute]; !seen {
			attributes = append(attributes, attribute)
		}
		byAttribute[attribute] = append(byAttribute[attribute], f)
	}
	for _, attribute := range attributes {
		detail := pluginDetail(p, byAttribute[attribute])
		if p.Enforce {
			diags.AddAttributeError(path.Root(attribute), "Invalid configuration", detail)
		} else {
			diags.AddAttributeWarning(path.Root(attribute), "Configuration may be rejected by Azure",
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

// pluginAttribute returns the azapi_resource attribute an ARM path lives in.
func pluginAttribute(armPath string) string {
	switch armPath {
	case "name", "location":
		return armPath
	}
	return "body"
}
