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
	sensitive := types.DynamicValue(types.ObjectValueMust(
		map[string]attr.Type{
			"properties": types.ObjectType{AttrTypes: map[string]attr.Type{
				"retention": types.StringType,
				"secret":    types.StringType,
			}},
		},
		map[string]attr.Value{
			"properties": types.ObjectValueMust(
				map[string]attr.Type{"retention": types.StringType, "secret": types.StringType},
				map[string]attr.Value{"retention": types.StringValue("ignored"), "secret": types.StringValue("s3cr3t")},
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

	got, ok := pluginDocument(model, body, sensitive)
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
			// Present in sensitive_body only: never checked, and never secret.
			"secret": plugins.Hidden,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("pluginDocument = %#v, want %#v", got, want)
	}

	if _, ok := pluginDocument(model, types.DynamicUnknown(), types.DynamicNull()); ok {
		t.Error("unknown body: want not ok")
	}
	if doc, ok := pluginDocument(&AzapiResourceModel{Name: types.StringNull(), Location: types.StringValue("eastus2")}, types.DynamicNull(), types.DynamicNull()); !ok ||
		!reflect.DeepEqual(doc, map[string]any{"location": "eastus2"}) {
		t.Errorf("null body = %v, %v; want location only", doc, ok)
	}
	unknownIdentity := &AzapiResourceModel{Identity: types.ListUnknown(identity.Model{}.ModelType())}
	if doc, _ := pluginDocument(unknownIdentity, types.DynamicNull(), types.DynamicNull()); !plugins.IsUnknown(doc["identity"]) {
		t.Errorf("unknown identity = %v, want Unknown", doc["identity"])
	}
}

func TestPluginMergeHidden(t *testing.T) {
	doc := map[string]any{
		"properties": map[string]any{"public": "p", "nested": map[string]any{"a": 1.0}, "cleared": nil},
		"sku":        "Standard",
	}
	mergeHidden(doc, map[string]any{
		"properties": map[string]any{
			"public":   "overridden",
			"password": "secret",
			"nested":   map[string]any{"a": 2.0, "key": "k"},
			"cleared":  "set",
			"omitted":  nil,
		},
		"sku":   map[string]any{"name": "x"},
		"token": "t",
	})
	want := map[string]any{
		"properties": map[string]any{
			"public":   "p",
			"password": plugins.Hidden,
			"nested":   map[string]any{"a": 1.0, "key": plugins.Hidden},
			"cleared":  plugins.Hidden,
		},
		"sku":   "Standard",
		"token": plugins.Hidden,
	}
	if !reflect.DeepEqual(doc, want) {
		t.Errorf("mergeHidden = %#v, want %#v", doc, want)
	}
}

func TestPluginWithoutIgnoredPaths(t *testing.T) {
	planned := map[string]any{"properties": map[string]any{"a": 2.0, "b": "new", "c": true}}
	prior := map[string]any{"properties": map[string]any{"a": 1.0, "c": true}}
	got := withoutIgnoredPaths(planned, prior, []string{"properties.a", "properties.b"})
	want := map[string]any{"properties": map[string]any{"a": 1.0, "c": true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("withoutIgnoredPaths = %#v, want %#v", got, want)
	}

	unknown := map[string]any{"properties": map[string]any{"a": plugins.Unknown, "d": plugins.Unknown}}
	got = withoutIgnoredPaths(unknown, prior, []string{"properties.a"})
	if v, _ := plugins.Value(got, "properties.a"); v != 1.0 {
		t.Errorf("ignored unknown value = %v, want the prior 1", v)
	}
	if v, _ := plugins.Value(got, "properties.d"); !plugins.IsUnknown(v) {
		t.Errorf("value not ignored = %v, want it kept Unknown", v)
	}
}

func TestAddPluginFindingsSeverity(t *testing.T) {
	findings := []plugins.Finding{
		{Path: "properties.a", Message: "is invalid"},
		{Path: "properties.b", Message: "is ignored", Severity: plugins.Warning},
	}
	policy := plugins.Policy{Enabled: true}
	for _, tc := range []struct {
		name                     string
		resourceType, apiVersion string
		enforced                 bool
	}{
		// Enforced and verified with this API version.
		{"verified", "Microsoft.Storage/storageAccounts", "2025-06-01", true},
		// Advisory.
		{"advisory", "Microsoft.Authorization/roleAssignments", "2022-04-01", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := plugins.Activate(catalog.Registry.Lookup(tc.resourceType, tc.apiVersion), tc.apiVersion, policy, plugins.ModeInherit)
			if a == nil {
				t.Fatal("no active plugin")
			}
			var diags diag.Diagnostics
			addPluginFindings(&diags, a, findings)
			var errs, warnings []string
			for _, d := range diags {
				if d.Severity() == diag.SeverityError {
					errs = append(errs, d.Detail())
				} else {
					warnings = append(warnings, d.Detail())
				}
			}
			wantErrs, wantWarnings := 0, 2
			if tc.enforced {
				wantErrs, wantWarnings = 1, 1
			}
			if len(errs) != wantErrs || len(warnings) != wantWarnings {
				t.Fatalf("errors %q, warnings %q; want %d errors and %d warnings", errs, warnings, wantErrs, wantWarnings)
			}
			if tc.enforced && (!strings.Contains(errs[0], "properties.a") || !strings.Contains(warnings[0], "properties.b")) {
				t.Errorf("the error must carry the Error finding and the warning the Warning finding: %q, %q", errs, warnings)
			}
		})
	}
}

func TestWithPluginDrift(t *testing.T) {
	const resourceType, apiVersion = "Microsoft.KeyVault/vaults", "2025-05-01"
	p := catalog.Registry.Lookup(resourceType, apiVersion)
	configured := func() utils.UpdateJsonOption {
		return utils.UpdateJsonOption{ListUniqueIdProperty: map[string]string{"properties.networkAcls.ipRules": "action"}}
	}
	allowDrift := plugins.Policy{Enabled: true, Allowed: map[string][]plugins.Effect{resourceType: {plugins.EffectDrift}}}

	for _, tc := range []struct {
		name   string
		policy plugins.Policy
		mode   plugins.Mode
	}{
		{"inherit", allowDrift, plugins.ModeInherit},
		{"full, drift not allowed", plugins.Policy{Enabled: true}, plugins.ModeFull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			option := withPluginDrift(configured(), plugins.Activate(p, apiVersion, tc.policy, tc.mode))
			if !reflect.DeepEqual(option.ListUniqueIdProperty, configured().ListUniqueIdProperty) || option.Equivalent != nil {
				t.Errorf("option = %+v; want it unchanged", option)
			}
		})
	}

	t.Run("full, drift allowed", func(t *testing.T) {
		option := withPluginDrift(configured(), plugins.Activate(p, apiVersion, allowDrift, plugins.ModeFull))
		if got := option.ListUniqueIdProperty["properties.networkAcls.ipRules"]; got != "action" {
			t.Errorf("ipRules list key = %q, want the configured %q", got, "action")
		}
		if got := option.ListUniqueIdProperty["properties.networkAcls.virtualNetworkRules"]; got != "id" {
			t.Errorf("virtualNetworkRules list key = %q, want the plugin's %q", got, "id")
		}
		if option.Equivalent == nil {
			t.Error("Equivalent is nil; want the plugin's equivalences")
		}
		if p.ListKeys()["properties.networkAcls.ipRules"] != "value" {
			t.Error("withPluginDrift modified the plugin's list keys")
		}
	})

	if option := withPluginDrift(configured(), nil); !reflect.DeepEqual(option.ListUniqueIdProperty, configured().ListUniqueIdProperty) {
		t.Errorf("no active plugin: option = %+v; want it unchanged", option)
	}
}
