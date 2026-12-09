package provider

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/catalog"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

type resourcePluginsData struct {
	Enabled        types.Bool `tfsdk:"enabled"`
	AllowedEffects types.Map  `tfsdk:"allowed_effects"`
	DisabledRules  types.Map  `tfsdk:"disabled_rules"`
}

func resourcePluginsSchema() schema.Attribute {
	effects := make([]string, len(plugins.Effects))
	for i, e := range plugins.Effects {
		effects[i] = fmt.Sprintf("`%s`", e)
	}
	return schema.SingleNestedAttribute{
		Optional:            true,
		MarkdownDescription: "Resource plugins for `azapi_resource`: curated rules for the resource types the provider has plugins for. See [Feature: Resource Plugins](guides/feature_resource_plugins.html) to learn more.",
		Attributes: map[string]schema.Attribute{
			"enabled": schema.BoolAttribute{
				Optional:            true,
				MarkdownDescription: "Enable resource plugins. The default is `false`. When enabled, `azapi_resource` reports plan-time diagnostics for `name` and `body`; a resource must also set `resource_plugin = \"full\"` for the effects listed in `allowed_effects` to apply. This can also be sourced from the `ARM_ENABLE_RESOURCE_PLUGINS` Environment Variable.",
			},
			"allowed_effects": schema.MapAttribute{
				Optional:            true,
				ElementType:         types.ListType{ElemType: types.StringType},
				MarkdownDescription: "The effects beyond diagnostics that resources of each type may opt into with `resource_plugin = \"full\"`, keyed by resource type, e.g. `{ \"Microsoft.Storage/storageAccounts\" = [\"replace\", \"request\"] }`. Possible effects are " + strings.Join(effects, ", ") + ". A type that is not listed gets diagnostics only.",
			},
			"disabled_rules": schema.MapAttribute{
				Optional:            true,
				ElementType:         types.ListType{ElemType: types.StringType},
				MarkdownDescription: "The IDs of rules that never run, keyed by resource type. Every finding names the ID of its rule.",
			},
		},
	}
}

// expandResourcePlugins returns the policy the resource_plugins attribute and
// the ARM_ENABLE_RESOURCE_PLUGINS environment variable configure.
func expandResourcePlugins(ctx context.Context, v types.Object) (plugins.Policy, diag.Diagnostics) {
	var diags diag.Diagnostics
	data := resourcePluginsData{Enabled: types.BoolNull()}
	if !v.IsNull() && !v.IsUnknown() {
		if diags.Append(v.As(ctx, &data, basetypes.ObjectAsOptions{})...); diags.HasError() {
			return plugins.Policy{}, diags
		}
	}
	pol := plugins.Policy{Enabled: data.Enabled.ValueBool()}
	if data.Enabled.IsNull() {
		pol.Enabled = os.Getenv("ARM_ENABLE_RESOURCE_PLUGINS") == "true"
	}
	var allowed, disabled map[string][]string
	diags.Append(data.AllowedEffects.ElementsAs(ctx, &allowed, false)...)
	diags.Append(data.DisabledRules.ElementsAs(ctx, &disabled, false)...)
	if diags.HasError() {
		return plugins.Policy{}, diags
	}
	if len(allowed) != 0 {
		pol.Allowed = make(map[string][]plugins.Effect, len(allowed))
		for t, effects := range allowed {
			for _, e := range effects {
				pol.Allowed[t] = append(pol.Allowed[t], plugins.Effect(e))
			}
		}
	}
	pol.Disabled = disabled
	for _, err := range pol.Validate(catalog.Registry) {
		diags.AddAttributeError(path.Root("resource_plugins"), "Invalid resource_plugins", err.Error())
	}
	return pol, diags
}
