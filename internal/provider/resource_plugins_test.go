package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestExpandResourcePlugins(t *testing.T) {
	ctx := context.Background()
	objectType := resourcePluginsSchema().GetType().(types.ObjectType)
	listOfStrings := types.ListType{ElemType: types.StringType}
	object := func(enabled attr.Value, enforced attr.Value, allowed attr.Value) types.Object {
		return types.ObjectValueMust(objectType.AttrTypes, map[string]attr.Value{
			"enabled":         enabled,
			"enforced_types":  enforced,
			"allowed_effects": allowed,
			"disabled_rules":  types.MapNull(listOfStrings),
		})
	}
	nullObject := object(types.BoolNull(), types.ListNull(types.StringType), types.MapNull(listOfStrings))
	storage := types.StringValue("Microsoft.Storage/storageAccounts")

	cases := []struct {
		name     string
		value    types.Object
		env      string
		enabled  bool
		warnings int
		errors   int
	}{
		{name: "omitted", value: types.ObjectNull(objectType.AttrTypes)},
		{name: "omitted, environment enables", value: types.ObjectNull(objectType.AttrTypes), env: "true", enabled: true},
		{name: "unknown", value: types.ObjectUnknown(objectType.AttrTypes), env: "true", warnings: 1},
		{name: "empty object", value: nullObject},
		{name: "enabled only", value: object(types.BoolValue(true), types.ListNull(types.StringType), types.MapNull(listOfStrings)), enabled: true},
		{name: "unknown value", value: object(types.BoolValue(true), types.ListUnknown(types.StringType), types.MapNull(listOfStrings)), warnings: 1},
		{name: "unknown element", value: object(types.BoolValue(true), types.ListValueMust(types.StringType, []attr.Value{types.StringUnknown()}), types.MapNull(listOfStrings)), warnings: 1},
		{name: "unknown nested element", value: object(types.BoolValue(true), types.ListNull(types.StringType), types.MapValueMust(listOfStrings, map[string]attr.Value{
			"Microsoft.Storage/storageAccounts": types.ListValueMust(types.StringType, []attr.Value{types.StringUnknown()}),
		})), warnings: 1},
		{name: "unknown type warns", value: object(types.BoolValue(true), types.ListValueMust(types.StringType, []attr.Value{types.StringValue("Microsoft.Foo/bars")}), types.MapNull(listOfStrings)), enabled: true, warnings: 1},
		{name: "duplicate type fails", value: object(types.BoolValue(true), types.ListValueMust(types.StringType, []attr.Value{storage, types.StringValue("microsoft.storage/storageaccounts")}), types.MapNull(listOfStrings)), errors: 1},
		{name: "invalid effect fails", value: object(types.BoolValue(true), types.ListNull(types.StringType), types.MapValueMust(listOfStrings, map[string]attr.Value{
			"Microsoft.Storage/storageAccounts": types.ListValueMust(types.StringType, []attr.Value{types.StringValue("everything")}),
		})), errors: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ARM_ENABLE_RESOURCE_PLUGINS", tc.env)
			pol, diags := expandResourcePlugins(ctx, tc.value)
			if got := diags.ErrorsCount(); got != tc.errors {
				t.Fatalf("got %d errors, want %d: %v", got, tc.errors, diags)
			}
			if got := diags.WarningsCount(); got != tc.warnings {
				t.Fatalf("got %d warnings, want %d: %v", got, tc.warnings, diags)
			}
			if tc.errors == 0 && pol.Enabled != tc.enabled {
				t.Fatalf("got enabled %t, want %t", pol.Enabled, tc.enabled)
			}
		})
	}
}
