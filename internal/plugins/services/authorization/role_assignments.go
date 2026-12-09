package authorization

import (
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// RoleAssignments returns the plugin for Microsoft.Authorization/roleAssignments.
// Rules follow the azapi_role_assignment typed resource; they are not confirmed
// live, so the plugin is advisory.
func RoleAssignments() plugins.Plugin {
	return plugins.Plugin{
		Type:     "Microsoft.Authorization/roleAssignments",
		Versions: plugins.From("2020-04-01-preview"),
		Previews: true,
		Rules: plugins.Rules{
			Validate: map[string][]plugins.Check{
				"name":                        {plugins.UUID},
				"properties.principalId":      {plugins.UUID},
				"properties.roleDefinitionId": {plugins.ResourceID("Microsoft.Authorization/roleDefinitions")},
				"properties.principalType":    {plugins.KnownValues()},
				"properties.description":      {plugins.StringNotMatch(`^$`, "must not be empty")},
				"properties.condition":        {plugins.StringNotMatch(`^$`, "must not be empty")},
				"properties.conditionVersion": {plugins.OneOfIgnoreCase("2.0")},
			},
			ForceNew: []string{"properties.principalId"},
			// Azure may return the GUID in another case.
			Equivalent: map[string]plugins.Equivalence{
				"properties.principalId": plugins.IgnoreCase,
			},
			Requirements: []plugins.Requirement{
				{
					Path:    "properties.conditionVersion",
					When:    plugins.Present("properties.conditionVersion"),
					Then:    plugins.Present("properties.condition"),
					Message: "requires `properties.condition`",
				},
				{
					Path: "properties.delegatedManagedIdentityResourceId",
					Then: plugins.Absent("properties.delegatedManagedIdentityResourceId"),
					Message: `needs read_query_parameters = { tenantId = ["<identity tenant ID>"] } when the identity is in another tenant; ` +
						"without it, Azure returns 404 when reading the role assignment and Terraform drops it from state",
					Severity: plugins.Warning,
				},
			},
			// Advisory: these never run until the plugin is verified.
			ClearOnRemove: []plugins.RequestRule{
				{Path: "properties.description", Evidence: clearEvidence},
				{Path: "properties.condition", Evidence: clearEvidence},
				{Path: "properties.conditionVersion", Evidence: clearEvidence},
			},
		},
	}
}

// clearEvidence is not live evidence: the azapi_role_assignment typed
// resource sends null for these when they are removed.
const clearEvidence = "not confirmed live; the azapi_role_assignment typed resource sends null to clear it"
