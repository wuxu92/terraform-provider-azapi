package services

import (
	"math/big"
	"reflect"
	"strings"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/azure/identity"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/catalog"
	"github.com/Azure/terraform-provider-azapi/utils"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestPluginDocument(t *testing.T) {
	body := types.DynamicValue(types.ObjectValueMust(
		map[string]attr.Type{
			"properties": types.ObjectType{AttrTypes: map[string]attr.Type{
				"tenantId":       types.StringType,
				"retention":      types.NumberType,
				"accessPolicies": types.TupleType{ElemTypes: []attr.Type{types.StringType, types.DynamicType}},
			}},
		},
		map[string]attr.Value{
			"properties": types.ObjectValueMust(
				map[string]attr.Type{
					"tenantId":       types.StringType,
					"retention":      types.NumberType,
					"accessPolicies": types.TupleType{ElemTypes: []attr.Type{types.StringType, types.DynamicType}},
				},
				map[string]attr.Value{
					"tenantId":  types.StringUnknown(),
					"retention": types.NumberValue(big.NewFloat(7)),
					"accessPolicies": types.TupleValueMust(
						[]attr.Type{types.StringType, types.DynamicType},
						[]attr.Value{types.StringValue("a"), types.DynamicNull()},
					),
				},
			),
		},
	))
	const uai = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.ManagedIdentity/userAssignedIdentities/id1"
	model := &AzapiResourceModel{
		Name:     types.StringValue("kvdemo"),
		Location: types.StringUnknown(),
		Tags:     types.MapValueMust(types.StringType, map[string]attr.Value{"env": types.StringValue("dev")}),
		Identity: identity.ToList(identity.Model{
			Type:        types.StringValue("SystemAssigned, UserAssigned"),
			IdentityIDs: types.ListValueMust(types.StringType, []attr.Value{types.StringValue(uai)}),
		}),
	}

	got, ok := pluginDocument(model, body)
	if !ok {
		t.Fatal("pluginDocument reported an unusable body")
	}
	want := map[string]any{
		"name":     "kvdemo",
		"location": plugins.Unknown,
		"tags":     map[string]any{"env": "dev"},
		"identity": map[string]any{
			"type":                   "SystemAssigned, UserAssigned",
			"userAssignedIdentities": map[string]any{uai: map[string]any{}},
		},
		"properties": map[string]any{
			"tenantId":       plugins.Unknown,
			"retention":      7.0,
			"accessPolicies": []any{"a", nil},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("pluginDocument = %#v, want %#v", got, want)
	}

	if _, ok := pluginDocument(model, types.DynamicUnknown()); ok {
		t.Error("unknown body: want not ok")
	}
	if doc, ok := pluginDocument(&AzapiResourceModel{Name: types.StringNull(), Location: types.StringValue("eastus2")}, types.DynamicNull()); !ok ||
		!reflect.DeepEqual(doc, map[string]any{"location": "eastus2"}) {
		t.Errorf("null body = %v, %v; want location only", doc, ok)
	}
	unknownIdentity := &AzapiResourceModel{Identity: types.ListUnknown(identity.Model{}.ModelType())}
	if doc, _ := pluginDocument(unknownIdentity, types.DynamicNull()); !plugins.IsUnknown(doc["identity"]) {
		t.Errorf("unknown identity = %v, want Unknown", doc["identity"])
	}
}

func TestAddPluginFindingsSeverity(t *testing.T) {
	findings := []plugins.Finding{
		{Path: "properties.a", Message: "is invalid"},
		{Path: "properties.b", Message: "is ignored", Severity: plugins.Warning},
	}
	for _, enforce := range []bool{true, false} {
		var diags diag.Diagnostics
		addPluginFindings(&diags, &plugins.Plugin{Type: "Microsoft.Test/things", Enforce: enforce}, findings)
		var errs, warnings []string
		for _, d := range diags {
			if d.Severity() == diag.SeverityError {
				errs = append(errs, d.Detail())
			} else {
				warnings = append(warnings, d.Detail())
			}
		}
		wantErrs, wantWarnings := 0, 2
		if enforce {
			wantErrs, wantWarnings = 1, 1
		}
		if len(errs) != wantErrs || len(warnings) != wantWarnings {
			t.Errorf("enforce=%v: errors %q, warnings %q; want %d errors and %d warnings", enforce, errs, warnings, wantErrs, wantWarnings)
		}
		if enforce && (!strings.Contains(errs[0], "properties.a") || !strings.Contains(warnings[0], "properties.b")) {
			t.Errorf("enforce=true: the error must carry the Error finding and the warning the Warning finding: %q, %q", errs, warnings)
		}
	}
}

func TestWithPluginDriftKeepsUserListKeys(t *testing.T) {
	p := catalog.Registry.Lookup("Microsoft.KeyVault/vaults", "2025-05-01")
	option := withPluginDrift(utils.UpdateJsonOption{ListUniqueIdProperty: map[string]string{"properties.networkAcls.ipRules": "action"}}, p)
	if got := option.ListUniqueIdProperty["properties.networkAcls.ipRules"]; got != "action" {
		t.Errorf("ipRules list key = %q, want the configured %q", got, "action")
	}
	if got := option.ListUniqueIdProperty["properties.networkAcls.virtualNetworkRules"]; got != "id" {
		t.Errorf("virtualNetworkRules list key = %q, want the plugin's %q", got, "id")
	}
	if p.ListKeys()["properties.networkAcls.ipRules"] != "value" {
		t.Error("withPluginDrift modified the plugin's list keys")
	}
}
