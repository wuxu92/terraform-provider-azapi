package authorization_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/azure"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/authorization"
	"github.com/Azure/terraform-provider-azapi/utils"
)

const (
	assignmentName = "8b0e6c2a-4f0c-5c34-9d1e-6a0f6c1d2e3f"
	principalID    = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	readerRole     = "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/acdd72a7-3385-48ef-bd42-f606fba81ae7"
)

func roleAssignmentPlugin(t *testing.T) *plugins.Plugin {
	t.Helper()
	r, err := plugins.NewRegistry(authorization.RoleAssignments())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return r.Lookup("Microsoft.Authorization/roleAssignments", "2022-04-01")
}

func assignment(properties map[string]any) map[string]any {
	return map[string]any{"name": assignmentName, "properties": properties}
}

func TestRoleAssignmentValidate(t *testing.T) {
	p := roleAssignmentPlugin(t)
	valid := func() map[string]any {
		return map[string]any{
			"principalId":      principalID,
			"roleDefinitionId": readerRole,
			"principalType":    "servicePrincipal",
			"description":      "read access for the pipeline",
			"condition":        "@Resource[Microsoft.Storage/storageAccounts/blobServices/containers:name] StringEqualsIgnoreCase 'logs'",
			"conditionVersion": "2.0",
		}
	}
	def, err := azure.GetResourceDefinition("Microsoft.Authorization/roleAssignments", "2022-04-01")
	if err != nil || def == nil {
		t.Fatalf("loading definition: %v", err)
	}
	if findings := p.Validate(assignment(valid()), def); len(findings) != 0 {
		t.Fatalf("valid assignment: unexpected findings %v", findings)
	}
	for _, id := range []string{
		"/providers/Microsoft.Authorization/roleDefinitions/acdd72a7-3385-48ef-bd42-f606fba81ae7",
		"/providers/Microsoft.Management/managementGroups/mg1/providers/Microsoft.Authorization/roleDefinitions/acdd72a7-3385-48ef-bd42-f606fba81ae7",
	} {
		properties := valid()
		properties["roleDefinitionId"] = id
		if findings := p.Validate(assignment(properties), def); len(findings) != 0 {
			t.Errorf("role definition %s: unexpected findings %v", id, findings)
		}
	}

	cases := []struct {
		name     string
		mutate   func(doc map[string]any)
		wantPath string
	}{
		{"name not a uuid", func(doc map[string]any) { doc["name"] = "reader-for-pipeline" }, "name"},
		{"principal not a uuid", func(doc map[string]any) { props(doc)["principalId"] = "my-app" }, "properties.principalId"},
		{"role definition is another resource", func(doc map[string]any) {
			props(doc)["roleDefinitionId"] = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg"
		}, "properties.roleDefinitionId"},
		{"role definition is a name", func(doc map[string]any) { props(doc)["roleDefinitionId"] = "Reader" }, "properties.roleDefinitionId"},
		{"unknown principal type", func(doc map[string]any) { props(doc)["principalType"] = "Robot" }, "properties.principalType"},
		{"empty description", func(doc map[string]any) { props(doc)["description"] = "" }, "properties.description"},
		{"empty condition", func(doc map[string]any) { props(doc)["condition"] = "" }, "properties.condition"},
		{"condition version 1.0", func(doc map[string]any) { props(doc)["conditionVersion"] = "1.0" }, "properties.conditionVersion"},
	}
	for _, c := range cases {
		doc := assignment(valid())
		c.mutate(doc)
		findings := p.Validate(doc, def)
		if len(findings) != 1 || findings[0].Path != c.wantPath {
			t.Errorf("%s: findings = %v, want one at %s", c.name, findings, c.wantPath)
		}
	}
}

func props(doc map[string]any) map[string]any {
	return doc["properties"].(map[string]any)
}

func TestRoleAssignmentPrincipalChangeReplaces(t *testing.T) {
	p := roleAssignmentPlugin(t)
	with := func(principal, role any) map[string]any {
		return assignment(map[string]any{"principalId": principal, "roleDefinitionId": role})
	}
	otherRole := "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/2a2b9908-6ea1-4ae2-8e65-a410df84e7d1"
	cases := []struct {
		name           string
		prior, planned map[string]any
		replace        bool
	}{
		{"create", nil, with(principalID, readerRole), false},
		{"unchanged", with(principalID, readerRole), with(principalID, readerRole), false},
		{"principal changed", with(principalID, readerRole), with("4c9c2e1a-6b1e-4f5d-9a4b-3d2f1e0c9b8a", readerRole), true},
		{"principal re-cased", with(principalID, readerRole), with(strings.ToUpper(principalID), readerRole), false},
		{"principal unknown", with(principalID, readerRole), with(plugins.Unknown, readerRole), true},
		{"role changed in place", with(principalID, readerRole), with(principalID, otherRole), false},
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Prior: c.prior, Planned: c.planned})
		replaced := len(got.Replace) == 1 && got.Replace[0].Path == "properties.principalId"
		if replaced != c.replace || len(got.Findings) != 0 || len(got.Replace) > 1 {
			t.Errorf("%s: PlanDiff = %+v, want replace=%v and no findings", c.name, got, c.replace)
		}
	}
}

// TestRoleAssignmentDrift checks that a principal ID Azure returns in another
// case reads back as the configured one, so it neither drifts nor replaces.
func TestRoleAssignmentDrift(t *testing.T) {
	p := roleAssignmentPlugin(t)
	config := assignment(map[string]any{"principalId": strings.ToUpper(principalID)})
	remote := assignment(map[string]any{"principalId": principalID})
	if got := utils.UpdateObject(config, remote, utils.UpdateJsonOption{Equivalent: p.Equivalent}); !reflect.DeepEqual(got, config) {
		t.Errorf("UpdateObject = %v, want the configuration %v", got, config)
	}
}

func TestRoleAssignmentRequirements(t *testing.T) {
	p := roleAssignmentPlugin(t)
	base := func(extra map[string]any) map[string]any {
		properties := map[string]any{"principalId": principalID, "roleDefinitionId": readerRole}
		for k, v := range extra {
			properties[k] = v
		}
		return assignment(properties)
	}
	cases := []struct {
		name     string
		planned  map[string]any
		wantPath string
		severity plugins.Severity
	}{
		{"version without condition", base(map[string]any{"conditionVersion": "2.0"}), "properties.conditionVersion", plugins.Error},
		{"delegated identity", base(map[string]any{
			"delegatedManagedIdentityResourceId": "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.ManagedIdentity/userAssignedIdentities/id",
		}), "properties.delegatedManagedIdentityResourceId", plugins.Warning},
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Planned: c.planned}).Findings
		if len(got) != 1 || got[0].Path != c.wantPath || got[0].Severity != c.severity {
			t.Errorf("%s: findings = %+v, want one at %s with severity %v", c.name, got, c.wantPath, c.severity)
		}
	}
	for _, planned := range []map[string]any{
		base(nil),
		base(map[string]any{"condition": "@Resource[x] StringEquals 'y'", "conditionVersion": "2.0"}),
		base(map[string]any{"condition": "@Resource[x] StringEquals 'y'"}),
		base(map[string]any{"conditionVersion": "2.0", "condition": plugins.Unknown}),
	} {
		if got := p.PlanDiff(plugins.Diff{Planned: planned}).Findings; len(got) != 0 {
			t.Errorf("planned %v: unexpected findings %+v", planned, got)
		}
	}
}

func TestRoleAssignmentPreparePutClearsRemovedProperties(t *testing.T) {
	p := roleAssignmentPlugin(t)
	remote := map[string]any{"properties": map[string]any{
		"principalId":      principalID,
		"roleDefinitionId": readerRole,
		"description":      "old",
		"condition":        "@Resource[x] StringEquals 'old'",
		"conditionVersion": "2.0",
	}}
	cases := []struct {
		name   string
		body   map[string]any
		remote map[string]any
		want   map[string]any
	}{
		{
			"create sends no nulls",
			map[string]any{"properties": map[string]any{"principalId": principalID}},
			nil,
			map[string]any{"properties": map[string]any{"principalId": principalID}},
		},
		{
			"update clears what the configuration removed",
			map[string]any{"properties": map[string]any{"principalId": principalID}},
			remote,
			map[string]any{"properties": map[string]any{
				"principalId": principalID, "description": nil, "condition": nil, "conditionVersion": nil,
			}},
		},
		{
			"update keeps imported values the configuration never set",
			map[string]any{"properties": map[string]any{"principalId": principalID}},
			remote,
			map[string]any{"properties": map[string]any{"principalId": principalID}},
		},
		{
			"update keeps configured values",
			map[string]any{"properties": map[string]any{
				"description": "new", "condition": "@Resource[x] StringEquals 'new'", "conditionVersion": "2.0",
			}},
			remote,
			map[string]any{"properties": map[string]any{
				"description": "new", "condition": "@Resource[x] StringEquals 'new'", "conditionVersion": "2.0",
			}},
		},
		{
			"update of an assignment without them",
			map[string]any{"properties": map[string]any{"principalId": principalID}},
			map[string]any{"properties": map[string]any{"principalId": principalID}},
			map[string]any{"properties": map[string]any{"principalId": principalID}},
		},
	}
	owned := p.OwnedPaths(map[string]any{"properties": map[string]any{"description": "d", "condition": "c", "conditionVersion": "2.0"}}, nil)
	for _, c := range cases {
		put := plugins.Put{Body: c.body, Update: c.remote != nil, Remote: c.remote}
		if c.name != "update keeps imported values the configuration never set" {
			put.Owned = owned
		}
		p.PreparePut(&put, nil)
		if !reflect.DeepEqual(c.body, c.want) {
			t.Errorf("%s: body = %v, want %v", c.name, c.body, c.want)
		}
	}
}
