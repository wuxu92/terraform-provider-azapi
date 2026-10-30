package authorization

import (
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// RoleAssignments returns the plugin for
// Microsoft.Authorization/roleAssignments.
//
// Rules port the azapi_role_assignment typed resource (azapi2,
// internal/typed/services/authorization/role_assignment_resource.go). They
// agree with AzureRM's azurerm_role_assignment schema except that, like the
// typed resource, they let roleDefinitionId and principalType change in place
// and accept only conditionVersion "2.0" (AzureRM also accepts "1.0").
//   - name and principalId are UUIDs, and roleDefinitionId is the ID of a role
//     definition.
//   - principalId cannot change: the API answers RoleAssignmentUpdateNotPermitted
//     when the tenant, application, principal or scope of an existing
//     assignment differs
//     (https://learn.microsoft.com/azure/role-based-access-control/troubleshooting).
//     It is a GUID, so values that differ only in case are the same principal.
//   - conditionVersion accepts only "2.0" (bicep description) and needs a
//     condition (AzureRM: "`condition_version` should not be set without
//     `condition`").
//   - description and condition cannot be empty.
//   - principalType is one of the values bicep declares; the bicep union is
//     open, so schema validation accepts any string.
//   - Reading an assignment whose delegated managed identity lives in another
//     tenant returns 404 unless the request names that tenant, which is why the
//     typed resource drops delegatedManagedIdentityResourceId. Here it is a
//     warning that points to read_query_parameters; the tenant of the identity
//     is not in the body, so the warning appears whenever the property is set.
//   - Removing description, condition or conditionVersion from the
//     configuration must send null to clear it; the typed resource sends null
//     for each one that is not configured.
//
// Not ported: after create, the typed resource waits until five consecutive
// reads succeed, for role assignment replication. Plugins cannot add waits;
// azapi_resource retries its read after create while it gets 404 or 403.
//
// The API rejections have not been confirmed live, so the plugin is advisory:
// its findings are warnings. The principalId replacement, which AzureRM also
// makes (principal_id is ForceNew), is planned.
func RoleAssignments() plugins.Plugin {
	return plugins.Plugin{
		Type:     "Microsoft.Authorization/roleAssignments",
		Versions: plugins.From("2020-04-01-preview"),
		Rules: plugins.Rules{
			Validate: map[string][]plugins.Check{
				"name":                        {plugins.UUID},
				"properties.principalId":      {plugins.UUID},
				"properties.roleDefinitionId": {plugins.ResourceID("Microsoft.Authorization/roleDefinitions")},
				"properties.principalType": {plugins.OneOfIgnoreCase(
					"User", "Group", "ServicePrincipal", "ForeignGroup", "Device", "AgentUser", "AgentServicePrincipal")},
				"properties.description":      {plugins.StringNotMatch(`^$`, "must not be empty")},
				"properties.condition":        {plugins.StringNotMatch(`^$`, "must not be empty")},
				"properties.conditionVersion": {plugins.OneOfIgnoreCase("2.0")},
			},
			ForceNew: []string{"properties.principalId"},
			// Principal IDs are GUIDs, which Azure may return in another case.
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
			BeforePut: clearRemovedProperties,
		},
	}
}

// clearablePaths are the properties an update keeps when the request omits
// them, so removing one from the configuration must send null.
var clearablePaths = []string{
	"properties.description",
	"properties.condition",
	"properties.conditionVersion",
}

// clearRemovedProperties sends null on update for each clearable property the
// request omits but the role assignment has.
func clearRemovedProperties(put *plugins.Put) {
	for _, path := range clearablePaths {
		if remote, _ := plugins.Value(put.Remote, path); remote != nil {
			plugins.SetIfAbsent(put.Body, path, nil)
		}
	}
}
