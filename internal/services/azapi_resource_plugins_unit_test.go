package services

import (
	"math/big"
	"reflect"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/hashicorp/terraform-plugin-framework/attr"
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
	model := &AzapiResourceModel{
		Name:     types.StringValue("kvdemo"),
		Location: types.StringUnknown(),
	}

	got, ok := pluginDocument(model, body)
	if !ok {
		t.Fatal("pluginDocument reported an unusable body")
	}
	want := map[string]any{
		"name":     "kvdemo",
		"location": plugins.Unknown,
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
}
