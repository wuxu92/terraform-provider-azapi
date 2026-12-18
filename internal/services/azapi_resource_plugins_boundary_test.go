package services_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/terraform-provider-azapi/internal/clients"
	"github.com/Azure/terraform-provider-azapi/internal/features"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/catalog"
	"github.com/Azure/terraform-provider-azapi/internal/services"
	"github.com/Azure/terraform-provider-azapi/internal/services/dynamic"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/identityschema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// These tests drive azapi_resource through ModifyPlan, Create and Update
// against a fake ARM endpoint, with the real plugins of the catalog, to pin
// where plugin effects reach Terraform and the requests sent to Azure.

const (
	boundaryResourceGroup = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg"
	boundaryTenant        = "11111111-1111-1111-1111-111111111111"

	boundaryStorage        = "Microsoft.Storage/storageAccounts"
	boundaryStorageVersion = "2025-06-01"
	boundaryVault          = "Microsoft.KeyVault/vaults"
	boundaryVaultVersion   = "2025-05-01"
	boundaryRole           = "Microsoft.Authorization/roleAssignments"
	boundaryRoleVersion    = "2022-04-01"

	boundaryReplaceSummary = "Resource replacement planned"
	boundaryEditsSummary   = "Request adjusted by resource plugin"
)

// fakeARM answers GET and PUT per resource path: a GET returns the resource
// last PUT or seeded, or 404; a PUT stores its body as the resource and
// records it.
type fakeARM struct {
	mu        sync.Mutex
	resources map[string][]byte
	puts      []map[string]any
	gets      int
}

func (f *fakeARM) seed(t *testing.T, id string, resource map[string]any) {
	t.Helper()
	b, err := json.Marshal(resource)
	if err != nil {
		t.Fatal(err)
	}
	f.resources[strings.ToLower(id)] = b
}

func (f *fakeARM) Do(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	respond := func(status int, body []byte) (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(body)),
			Request:    req,
		}, nil
	}
	key := strings.ToLower(req.URL.Path)
	switch req.Method {
	case http.MethodGet:
		f.gets++
		if b, ok := f.resources[key]; ok {
			return respond(http.StatusOK, b)
		}
		return respond(http.StatusNotFound, []byte(`{"error":{"code":"ResourceNotFound","message":"not found"}}`))
	case http.MethodPut:
		b, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		var body map[string]any
		if err := json.Unmarshal(b, &body); err != nil {
			return nil, err
		}
		f.puts = append(f.puts, body)
		f.resources[key] = b
		return respond(http.StatusOK, b)
	}
	return respond(http.StatusMethodNotAllowed, []byte(`{"error":{"code":"MethodNotAllowed","message":"unexpected method"}}`))
}

type boundaryHarness struct {
	t              *testing.T
	ctx            context.Context
	r              *services.AzapiResource
	arm            *fakeARM
	schema         schema.Schema
	identitySchema identityschema.Schema
}

func newBoundaryHarness(t *testing.T, pol plugins.Policy) *boundaryHarness {
	t.Helper()
	fake := &fakeARM{resources: map[string][]byte{}}
	client, err := clients.NewResourceClient(staticTokenCredential{}, &arm.ClientOptions{
		ClientOptions: policy.ClientOptions{Transport: fake},
	})
	if err != nil {
		t.Fatalf("building resource client: %+v", err)
	}
	f := features.Default()
	f.ResourcePlugins = pol
	h := &boundaryHarness{
		t:   t,
		ctx: context.Background(),
		r: &services.AzapiResource{ProviderData: &clients.Client{
			ResourceClient: client,
			Features:       f,
			Account:        clients.NewResourceManagerAccount(boundaryTenant, "00000000-0000-0000-0000-000000000000", nil),
		}},
		arm: fake,
	}
	var schemaResponse resource.SchemaResponse
	h.r.Schema(h.ctx, resource.SchemaRequest{}, &schemaResponse)
	h.schema = schemaResponse.Schema
	var identitySchemaResponse resource.IdentitySchemaResponse
	h.r.IdentitySchema(h.ctx, resource.IdentitySchemaRequest{}, &identitySchemaResponse)
	h.identitySchema = identitySchemaResponse.IdentitySchema
	return h
}

// allow returns a policy that enables plugins and allows effects for
// resourceType.
func allow(resourceType string, effects ...plugins.Effect) plugins.Policy {
	pol := plugins.Policy{Enabled: true}
	if len(effects) != 0 {
		pol.Allowed = map[string][]plugins.Effect{resourceType: effects}
	}
	return pol
}

// boundarySpec is an azapi_resource configuration.
type boundarySpec struct {
	resourceType, apiVersion, name, location string
	// body is JSON; the string "<unknown>" is a value known after apply.
	body string
	// mode is resource_plugin; "" leaves it null.
	mode     string
	ignore   []string
	triggers []string
	tags     map[string]string
}

func (s boundarySpec) id() string {
	return boundaryResourceGroup + "/providers/" + s.resourceType + "/" + s.name
}

// config returns the configuration's model, with the computed attributes null.
func (s boundarySpec) config(t *testing.T) services.AzapiResourceModel {
	t.Helper()
	m := services.NewDefaultAzapiResourceModel()
	m.Type = types.StringValue(s.resourceType + "@" + s.apiVersion)
	m.Name = types.StringValue(s.name)
	m.ParentID = types.StringValue(boundaryResourceGroup)
	if s.location != "" {
		m.Location = types.StringValue(s.location)
	}
	body, err := dynamic.FromJSONImplied([]byte(s.body))
	if err != nil {
		t.Fatalf("body %s: %v", s.body, err)
	}
	m.Body = body
	if s.mode != "" {
		m.ResourcePlugin = types.StringValue(s.mode)
	}
	if len(s.ignore) != 0 {
		values := make([]attr.Value, len(s.ignore))
		for i, p := range s.ignore {
			values[i] = types.StringValue(p)
		}
		m.IgnoreBodyChanges = types.ListValueMust(types.StringType, values)
	}
	if len(s.triggers) != 0 {
		values := make([]attr.Value, len(s.triggers))
		for i, p := range s.triggers {
			values[i] = types.StringValue(p)
		}
		m.ReplaceTriggersRefs = types.ListValueMust(types.StringType, values)
	}
	if len(s.tags) != 0 {
		values := make(map[string]attr.Value, len(s.tags))
		for k, v := range s.tags {
			values[k] = types.StringValue(v)
		}
		m.Tags = types.MapValueMust(types.StringType, values)
	}
	return m
}

// state returns the model of the resource as the last apply left it.
func (s boundarySpec) state(t *testing.T) services.AzapiResourceModel {
	m := s.config(t)
	m.ID = types.StringValue(s.id())
	return m
}

// setPrivate gives target, a request or response, an empty private state
// holding private.
func (h *boundaryHarness) setPrivate(target any, private map[string][]byte) {
	h.t.Helper()
	setEmptyPrivateState(target)
	d := reflect.ValueOf(target).Elem().FieldByName("Private").Interface().(services.PrivateData)
	for key, value := range private {
		if diags := d.SetKey(h.ctx, key, value); diags.HasError() {
			h.t.Fatalf("setting private %q: %+v", key, diags)
		}
	}
}

func (h *boundaryHarness) rawOf(m services.AzapiResourceModel) tftypes.Value {
	h.t.Helper()
	p := tfsdk.Plan{Schema: h.schema}
	if diags := p.Set(h.ctx, m); diags.HasError() {
		h.t.Fatalf("encoding model: %+v", diags)
	}
	return p.Raw
}

func (h *boundaryHarness) nullRaw() tftypes.Value {
	return tftypes.NewValue(h.schema.Type().TerraformType(h.ctx), nil)
}

func (h *boundaryHarness) nullIdentity() *tfsdk.ResourceIdentity {
	return &tfsdk.ResourceIdentity{
		Schema: h.identitySchema,
		Raw:    tftypes.NewValue(h.identitySchema.Type().TerraformType(h.ctx), nil),
	}
}

// plan runs ModifyPlan for config, an update of state or a create when state
// is nil, with private as the resource's private state.
func (h *boundaryHarness) plan(state *services.AzapiResourceModel, config services.AzapiResourceModel, private map[string][]byte) resource.ModifyPlanResponse {
	h.t.Helper()
	resp := h.planResult(state, config, private)
	if resp.Diagnostics.HasError() {
		h.t.Fatalf("ModifyPlan: %+v", resp.Diagnostics)
	}
	return resp
}

// planResult is plan, returning the errors in the response.
func (h *boundaryHarness) planResult(state *services.AzapiResourceModel, config services.AzapiResourceModel, private map[string][]byte) resource.ModifyPlanResponse {
	h.t.Helper()
	planned := config
	planned.ID = types.StringUnknown()
	planned.Output = types.DynamicUnknown()
	stateRaw := h.nullRaw()
	if state != nil {
		planned.ID = state.ID
		stateRaw = h.rawOf(*state)
	}
	req := resource.ModifyPlanRequest{
		Config: tfsdk.Config{Schema: h.schema, Raw: h.rawOf(config)},
		Plan:   tfsdk.Plan{Schema: h.schema, Raw: h.rawOf(planned)},
		State:  tfsdk.State{Schema: h.schema, Raw: stateRaw},
	}
	h.setPrivate(&req, private)
	resp := resource.ModifyPlanResponse{Plan: req.Plan}
	h.setPrivate(&resp, nil)
	h.r.ModifyPlan(h.ctx, req, &resp)
	return resp
}

// update applies plan, as ModifyPlan returned it, over state.
func (h *boundaryHarness) update(state, config services.AzapiResourceModel, plan tfsdk.Plan, private map[string][]byte) resource.UpdateResponse {
	h.t.Helper()
	req := resource.UpdateRequest{
		Config: tfsdk.Config{Schema: h.schema, Raw: h.rawOf(config)},
		Plan:   plan,
		State:  tfsdk.State{Schema: h.schema, Raw: h.rawOf(state)},
	}
	h.setPrivate(&req, private)
	// The framework starts the new state from the plan and the new private
	// state from the prior one.
	resp := resource.UpdateResponse{State: tfsdk.State{Schema: h.schema, Raw: plan.Raw}, Identity: h.nullIdentity()}
	h.setPrivate(&resp, private)
	h.r.Update(h.ctx, req, &resp)
	if resp.Diagnostics.HasError() {
		h.t.Fatalf("Update: %+v", resp.Diagnostics)
	}
	return resp
}

func (h *boundaryHarness) create(config services.AzapiResourceModel, plan tfsdk.Plan) resource.CreateResponse {
	h.t.Helper()
	req := resource.CreateRequest{
		Config: tfsdk.Config{Schema: h.schema, Raw: h.rawOf(config)},
		Plan:   plan,
	}
	resp := resource.CreateResponse{State: tfsdk.State{Schema: h.schema, Raw: h.nullRaw()}, Identity: h.nullIdentity()}
	h.setPrivate(&resp, nil)
	h.r.Create(h.ctx, req, &resp)
	if resp.Diagnostics.HasError() {
		h.t.Fatalf("Create: %+v", resp.Diagnostics)
	}
	return resp
}

// remoteSnapshot returns the plugin_remote private state Read keeps for the
// resource remote, under revision, or the plugin's current revision when
// revision is empty.
func remoteSnapshot(t *testing.T, resourceType, apiVersion string, remote map[string]any, revision string) map[string][]byte {
	t.Helper()
	p := catalog.Registry.Lookup(resourceType, apiVersion)
	if p == nil {
		t.Fatalf("no plugin for %s@%s", resourceType, apiVersion)
	}
	if revision == "" {
		revision = p.Revision()
	}
	b, err := json.Marshal(map[string]any{"revision": revision, "values": p.RemoteDocument(remote)})
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{"plugin_remote": b}
}

// diagnosticsOn returns the details of the diagnostics with summary, or on
// attribute when summary is empty.
func diagnosticsOn(diags diag.Diagnostics, attribute, summary string) []string {
	var out []string
	for _, d := range diags {
		if summary != "" && d.Summary() != summary {
			continue
		}
		if attribute != "" {
			withPath, ok := d.(diag.DiagnosticWithPath)
			if !ok || !withPath.Path().Equal(path.Root(attribute)) {
				continue
			}
		}
		out = append(out, d.Detail())
	}
	return out
}

func replacesBody(resp resource.ModifyPlanResponse) bool {
	return resp.RequiresReplace.Contains(path.Root("body"))
}

func storageSpec(mode, properties string) boundarySpec {
	return boundarySpec{
		resourceType: boundaryStorage, apiVersion: boundaryStorageVersion,
		name: "acctestsa", location: "eastus", mode: mode,
		body: `{"kind":"StorageV2","sku":{"name":"Standard_LRS"},"properties":` + properties + `}`,
	}
}

func storageRemote(properties map[string]any) map[string]any {
	return map[string]any{
		"id":         storageSpec("", "{}").id(),
		"location":   "eastus",
		"kind":       "StorageV2",
		"sku":        map[string]any{"name": "Standard_LRS", "tier": "Standard"},
		"properties": properties,
	}
}

func TestResourcePluginsBoundary_ForceNewChange(t *testing.T) {
	remote := storageRemote(map[string]any{"isHnsEnabled": false, "provisioningState": "Succeeded"})
	for _, tc := range []struct {
		name        string
		policy      plugins.Policy
		mode        string
		wantReplace bool
		// wantDenied is a rule ID the warning on resource_plugin must name.
		wantDenied string
	}{
		{name: "inherit", policy: allow(boundaryStorage, plugins.EffectReplace)},
		{name: "full, replace allowed", policy: allow(boundaryStorage, plugins.EffectReplace), mode: "full", wantReplace: true},
		{name: "full, replace not allowed", policy: allow(boundaryStorage, plugins.EffectRequest), mode: "full", wantDenied: "force_new:properties.isHnsEnabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBoundaryHarness(t, tc.policy)
			state := storageSpec(tc.mode, `{"isHnsEnabled":false}`).state(t)
			h.arm.seed(t, state.ID.ValueString(), remote)
			resp := h.plan(&state, storageSpec(tc.mode, `{"isHnsEnabled":true}`).config(t),
				remoteSnapshot(t, boundaryStorage, boundaryStorageVersion, remote, ""))

			if got := replacesBody(resp); got != tc.wantReplace {
				t.Errorf("RequiresReplace contains body = %v, want %v (%v)", got, tc.wantReplace, resp.RequiresReplace)
			}
			warnings := diagnosticsOn(resp.Diagnostics, "body", boundaryReplaceSummary)
			if tc.wantReplace != (len(warnings) == 1) {
				t.Errorf("replacement warnings = %q, want one only when the replacement is planned", warnings)
			}
			if tc.wantReplace && !strings.Contains(warnings[0], "force_new:properties.isHnsEnabled") {
				t.Errorf("replacement warning %q does not name the rule", warnings[0])
			}
			denied := strings.Join(diagnosticsOn(resp.Diagnostics, "resource_plugin", ""), "\n")
			if tc.wantDenied != "" && !strings.Contains(denied, tc.wantDenied) {
				t.Errorf("resource_plugin warnings %q do not name %s", denied, tc.wantDenied)
			}
			if tc.mode == "" && denied != "" {
				t.Errorf("inherit: unexpected resource_plugin warnings %q", denied)
			}
		})
	}
}

// TestResourcePluginsBoundary_NullForceNewNeverReplaces checks that an explicit
// HCL null reaches the plugin through ModifyPlan as a null, not as a value.
func TestResourcePluginsBoundary_NullForceNewNeverReplaces(t *testing.T) {
	remote := storageRemote(map[string]any{"isHnsEnabled": true})
	for _, tc := range []struct {
		name, isHnsEnabled string
		wantReplace        bool
	}{
		{"null", "null", false},
		// Control: the same plan with a value that differs replaces.
		{"false", "false", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBoundaryHarness(t, allow(boundaryStorage, plugins.EffectReplace))
			state := storageSpec("full", `{"isHnsEnabled":true}`).state(t)
			h.arm.seed(t, state.ID.ValueString(), remote)
			config := storageSpec("full", `{"isHnsEnabled":`+tc.isHnsEnabled+`,"minimumTlsVersion":"TLS1_2"}`).config(t)
			resp := h.plan(&state, config, remoteSnapshot(t, boundaryStorage, boundaryStorageVersion, remote, ""))
			if got := replacesBody(resp); got != tc.wantReplace {
				t.Errorf("RequiresReplace contains body = %v, want %v; diagnostics %v", got, tc.wantReplace, resp.Diagnostics)
			}
		})
	}
}

func TestResourcePluginsBoundary_IgnoredForceNewNeverReplaces(t *testing.T) {
	remote := storageRemote(map[string]any{"isHnsEnabled": false})
	for _, tc := range []struct {
		name        string
		ignore      []string
		wantReplace bool
	}{
		{"ignored", []string{"properties.isHnsEnabled"}, false},
		// Control: without ignore_body_changes the change replaces.
		{"not ignored", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBoundaryHarness(t, allow(boundaryStorage, plugins.EffectReplace))
			prior := storageSpec("full", `{"isHnsEnabled":false}`)
			prior.ignore = tc.ignore
			state := prior.state(t)
			// The unknown value keeps ModifyPlan from applying
			// ignore_body_changes to the planned body itself.
			next := storageSpec("full", `{"isHnsEnabled":true,"minimumTlsVersion":"<unknown>"}`)
			next.ignore = tc.ignore
			resp := h.plan(&state, next.config(t), remoteSnapshot(t, boundaryStorage, boundaryStorageVersion, remote, ""))
			if got := replacesBody(resp); got != tc.wantReplace {
				t.Errorf("RequiresReplace contains body = %v, want %v; diagnostics %v", got, tc.wantReplace, resp.Diagnostics)
			}
		})
	}
}

func vaultSpec(mode, properties string) boundarySpec {
	return boundarySpec{
		resourceType: boundaryVault, apiVersion: boundaryVaultVersion,
		name: "acctestkv", location: "eastus", mode: mode,
		body: `{"properties":{"tenantId":"` + boundaryTenant + `","sku":{"family":"A","name":"standard"}` + properties + `}}`,
	}
}

var vaultRemoteAccessPolicies = []any{map[string]any{
	"tenantId":    boundaryTenant,
	"objectId":    "22222222-2222-2222-2222-222222222222",
	"permissions": map[string]any{"keys": []any{"get", "list"}},
}}

func vaultRemote() map[string]any {
	return map[string]any{
		"id":       vaultSpec("", "").id(),
		"location": "eastus",
		"properties": map[string]any{
			"tenantId":             boundaryTenant,
			"sku":                  map[string]any{"family": "A", "name": "standard"},
			"accessPolicies":       vaultRemoteAccessPolicies,
			"enabledForDeployment": false,
			"vaultUri":             "https://acctestkv.vault.azure.net/",
		},
	}
}

func TestResourcePluginsBoundary_ModeChangeAloneSendsNothing(t *testing.T) {
	h := newBoundaryHarness(t, allow(boundaryVault, plugins.EffectReplace, plugins.EffectRequest, plugins.EffectDrift))
	// Under full, an update of this body would omit createMode and resend
	// the access policies.
	const properties = `,"createMode":"default"`
	state := vaultSpec("", properties).state(t)
	h.arm.seed(t, state.ID.ValueString(), vaultRemote())
	config := vaultSpec("full", properties).config(t)

	resp := h.plan(&state, config, nil)
	if replacesBody(resp) || len(resp.RequiresReplace) != 0 {
		t.Errorf("RequiresReplace = %v, want none", resp.RequiresReplace)
	}
	if edits := diagnosticsOn(resp.Diagnostics, "", boundaryEditsSummary); len(edits) != 0 {
		t.Errorf("request edit warnings %q, want none: no request is sent", edits)
	}

	h.arm.gets = 0
	h.update(state, config, resp.Plan, nil)
	if len(h.arm.puts) != 0 || h.arm.gets != 0 {
		t.Errorf("Update sent %d PUTs and %d GETs, want none", len(h.arm.puts), h.arm.gets)
	}
}

// TestResourcePluginsBoundary_VaultRequests checks the wiring of request
// rules through AzapiResource: Create sends what PreparePut adds, and Update
// reads the resource before PreparePut when PutNeedsRemote says so. The
// plugin acceptance suites cover what each rule does.
func TestResourcePluginsBoundary_VaultRequests(t *testing.T) {
	pol := allow(boundaryVault, plugins.EffectRequest)

	t.Run("create sends empty accessPolicies", func(t *testing.T) {
		h := newBoundaryHarness(t, pol)
		config := vaultSpec("full", "").config(t)
		resp := h.plan(nil, config, nil)
		edits := strings.Join(diagnosticsOn(resp.Diagnostics, "body", boundaryEditsSummary), "\n")
		if !strings.Contains(edits, "required_on_create:properties.accessPolicies") {
			t.Errorf("plan warnings %q do not name required_on_create:properties.accessPolicies", edits)
		}

		h.create(config, resp.Plan)
		if len(h.arm.puts) != 1 {
			t.Fatalf("Create sent %d PUTs, want 1", len(h.arm.puts))
		}
		got, ok := plugins.Value(h.arm.puts[0], "properties.accessPolicies")
		if list, isList := got.([]any); !ok || !isList || len(list) != 0 {
			t.Errorf("create PUT properties.accessPolicies = %#v, want []", got)
		}
	})

	for _, createMode := range []string{`"default"`, "null"} {
		t.Run("update omits createMode "+createMode+" and resends accessPolicies", func(t *testing.T) {
			h := newBoundaryHarness(t, pol)
			state := vaultSpec("full", `,"createMode":`+createMode).state(t)
			h.arm.seed(t, state.ID.ValueString(), vaultRemote())
			config := vaultSpec("full", `,"createMode":`+createMode+`,"enabledForDeployment":true`).config(t)

			resp := h.plan(&state, config, nil)
			edits := strings.Join(diagnosticsOn(resp.Diagnostics, "body", boundaryEditsSummary), "\n")
			for _, rule := range []string{"omit_on_update:properties.createMode", "preserve_children:properties.accessPolicies"} {
				if !strings.Contains(edits, rule) {
					t.Errorf("plan warnings %q do not name %s", edits, rule)
				}
			}

			h.update(state, config, resp.Plan, nil)
			if len(h.arm.puts) != 1 {
				t.Fatalf("Update sent %d PUTs, want 1", len(h.arm.puts))
			}
			put := h.arm.puts[0]
			if v, ok := put["properties"].(map[string]any)["createMode"]; ok {
				t.Errorf("update PUT sends createMode %v, want it omitted", v)
			}
			if v, _ := plugins.Value(put, "properties.enabledForDeployment"); v != true {
				t.Errorf("update PUT enabledForDeployment = %v, want the configured true", v)
			}
			if v, _ := plugins.Value(put, "properties.accessPolicies"); !reflect.DeepEqual(v, vaultRemoteAccessPolicies) {
				t.Errorf("update PUT accessPolicies = %#v, want Azure's %#v", v, vaultRemoteAccessPolicies)
			}
		})
	}
}

func TestResourcePluginsBoundary_AdvisoryClearOnRemoveDenied(t *testing.T) {
	h := newBoundaryHarness(t, allow(boundaryRole, plugins.EffectRequest))
	spec := func(properties string) boundarySpec {
		return boundarySpec{
			resourceType: boundaryRole, apiVersion: boundaryRoleVersion,
			name: "33333333-3333-3333-3333-333333333333", mode: "full",
			body: `{"properties":{"principalId":"44444444-4444-4444-4444-444444444444",` +
				`"roleDefinitionId":"/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/2a2b9908-6ea1-4ae2-8e65-a410df84e7d1"` +
				properties + `}}`,
		}
	}
	state := spec(`,"description":"managed by Terraform"`).state(t)
	h.arm.seed(t, state.ID.ValueString(), map[string]any{
		"id": state.ID.ValueString(),
		"properties": map[string]any{
			"principalId":      "44444444-4444-4444-4444-444444444444",
			"roleDefinitionId": "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/2a2b9908-6ea1-4ae2-8e65-a410df84e7d1",
			"description":      "managed by Terraform",
		},
	})
	// Even with ownership recorded, the rules of an advisory plugin do not run.
	private := map[string][]byte{"plugin_owned": []byte(`["properties.description"]`)}
	// principalType makes the update send a request.
	config := spec(`,"principalType":"User"`).config(t)

	resp := h.plan(&state, config, private)
	denied := strings.Join(diagnosticsOn(resp.Diagnostics, "resource_plugin", ""), "\n")
	if !strings.Contains(denied, "clear_on_remove:properties.description") || !strings.Contains(denied, "advisory") {
		t.Errorf("resource_plugin warnings %q do not name the denied clear_on_remove rules", denied)
	}
	if edits := diagnosticsOn(resp.Diagnostics, "", boundaryEditsSummary); len(edits) != 0 {
		t.Errorf("request edit warnings %q, want none", edits)
	}

	h.update(state, config, resp.Plan, private)
	if len(h.arm.puts) != 1 {
		t.Fatalf("Update sent %d PUTs, want 1", len(h.arm.puts))
	}
	properties, _ := h.arm.puts[0]["properties"].(map[string]any)
	if _, has := properties["description"]; has || properties["principalType"] != "User" {
		t.Errorf("update PUT properties = %v, want principalType User and no description", properties)
	}
}

func TestResourcePluginsBoundary_StaleRemoteSnapshotIgnored(t *testing.T) {
	remote := storageRemote(map[string]any{"isHnsEnabled": false})
	for _, tc := range []struct {
		name, revision string
		wantReplace    bool
	}{
		{"stale revision", "0000000000000000", false},
		// Control: the current revision supplies Azure's value.
		{"current revision", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBoundaryHarness(t, allow(boundaryStorage, plugins.EffectReplace))
			// The prior body lacks isHnsEnabled, so only the snapshot knows
			// Azure's value.
			state := storageSpec("full", `{}`).state(t)
			h.arm.seed(t, state.ID.ValueString(), remote)
			resp := h.plan(&state, storageSpec("full", `{"isHnsEnabled":true}`).config(t),
				remoteSnapshot(t, boundaryStorage, boundaryStorageVersion, remote, tc.revision))
			if got := replacesBody(resp); got != tc.wantReplace {
				t.Errorf("RequiresReplace contains body = %v, want %v; diagnostics %v", got, tc.wantReplace, resp.Diagnostics)
			}
		})
	}
}

// useVerifiedRoleAssignments makes activePlugin find, for the test, a role
// assignments plugin that is verified with boundaryRoleVersion and only
// clears properties.description: the catalog's is advisory, so its
// clear_on_remove rules never run. The test must not be parallel.
func useVerifiedRoleAssignments(t *testing.T) {
	t.Helper()
	registry, err := plugins.NewRegistry(plugins.Plugin{
		Type:             boundaryRole,
		Versions:         plugins.From(boundaryRoleVersion),
		Enforce:          true,
		VerifiedVersions: []string{boundaryRoleVersion},
		Rules: plugins.Rules{ClearOnRemove: []plugins.RequestRule{
			{Path: "properties.description", Evidence: "test only"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	saved := catalog.Registry
	catalog.Registry = registry
	t.Cleanup(func() { catalog.Registry = saved })
}

func TestResourcePluginsBoundary_ClearOnRemoveKeepsUpdate(t *testing.T) {
	useVerifiedRoleAssignments(t)
	spec := func(properties string) boundarySpec {
		return boundarySpec{
			resourceType: boundaryRole, apiVersion: boundaryRoleVersion,
			name: "33333333-3333-3333-3333-333333333333", mode: "full",
			body: `{"properties":{"principalId":"44444444-4444-4444-4444-444444444444"` + properties + `}}`,
		}
	}
	for _, tc := range []struct {
		name  string
		owned bool
	}{
		{"owned", true},
		// Control: a value Terraform never set is not cleared, so removing
		// it from the configuration is a no-op.
		{"not owned", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBoundaryHarness(t, allow(boundaryRole, plugins.EffectRequest))
			state := spec(`,"description":"d"`).state(t)
			h.arm.seed(t, state.ID.ValueString(), map[string]any{
				"id":         state.ID.ValueString(),
				"properties": map[string]any{"principalId": "44444444-4444-4444-4444-444444444444", "description": "d"},
			})
			var private map[string][]byte
			if tc.owned {
				private = map[string][]byte{"plugin_owned": []byte(`["properties.description"]`)}
			}
			config := spec("").config(t)

			resp := h.plan(&state, config, private)
			var planned services.AzapiResourceModel
			if diags := resp.Plan.Get(h.ctx, &planned); diags.HasError() {
				t.Fatalf("reading plan: %+v", diags)
			}
			want := state.Body
			if tc.owned {
				want = config.Body
			}
			if !dynamic.SemanticallyEqual(planned.Body, want) {
				got, _ := dynamic.ToJSON(planned.Body)
				t.Errorf("planned body = %s, want the %s body", got, map[bool]string{true: "configured", false: "prior"}[tc.owned])
			}
			edits := strings.Join(diagnosticsOn(resp.Diagnostics, "body", boundaryEditsSummary), "\n")
			if tc.owned != strings.Contains(edits, "clear_on_remove:properties.description") {
				t.Errorf("request edit warnings %q; want clear_on_remove:properties.description named only when owned", edits)
			}
			if !tc.owned {
				return
			}

			h.update(state, config, resp.Plan, private)
			if len(h.arm.puts) != 1 {
				t.Fatalf("Update sent %d PUTs, want 1", len(h.arm.puts))
			}
			properties, _ := h.arm.puts[0]["properties"].(map[string]any)
			if v, has := properties["description"]; !has || v != nil {
				t.Errorf("update PUT properties = %v, want description null", properties)
			}
		})
	}
}

// TestResourcePluginsBoundary_VersionBumpEvaluatesConfiguredVersion checks
// that when the body is a no-op but the request is still sent, here for a
// tags change, the plugin evaluates the configured API version, the one the
// PUT uses, and not the prior one kept in state.
func TestResourcePluginsBoundary_VersionBumpEvaluatesConfiguredVersion(t *testing.T) {
	const priorVersion = "2023-05-01"
	// Premium StorageV2 cannot enable hierarchical namespace.
	const body = `{"kind":"StorageV2","sku":{"name":"Premium_LRS"},"properties":{"isHnsEnabled":true}}`
	spec := func(apiVersion string, tags map[string]string) boundarySpec {
		return boundarySpec{
			resourceType: boundaryStorage, apiVersion: apiVersion,
			name: "acctestsa", location: "eastus", body: body, tags: tags,
		}
	}
	pol := plugins.Policy{Enabled: true, Enforced: []string{boundaryStorage}}
	h := newBoundaryHarness(t, pol)
	state := spec(priorVersion, map[string]string{"env": "a"}).state(t)
	remote := map[string]any{
		"id": state.ID.ValueString(), "location": "eastus", "kind": "StorageV2",
		"sku":        map[string]any{"name": "Premium_LRS"},
		"properties": map[string]any{"isHnsEnabled": true},
		"tags":       map[string]any{"env": "a"},
	}
	h.arm.seed(t, state.ID.ValueString(), remote)

	resp := h.planResult(&state, spec(boundaryStorageVersion, map[string]string{"env": "b"}).config(t), nil)
	// The plugin is verified with boundaryStorageVersion only: evaluated at
	// priorVersion, the finding would be a warning.
	errs := strings.Join(diagnosticsOn(resp.Diagnostics, "", ""), "\n")
	if !resp.Diagnostics.HasError() || !strings.Contains(errs, "hierarchical namespace") {
		t.Errorf("want the enforced finding as an error, got %v", resp.Diagnostics)
	}
}

// TestResourcePluginsBoundary_ReplaceTriggersRefsWinOverDrift checks that a
// change only a plugin's drift equivalence makes a no-op still triggers the
// replacement replace_triggers_refs asks for.
func TestResourcePluginsBoundary_ReplaceTriggersRefsWinOverDrift(t *testing.T) {
	for _, tc := range []struct {
		name        string
		triggers    []string
		wantReplace bool
	}{
		{"triggered", []string{"properties.sku.name"}, true},
		// Control: without replace_triggers_refs drift suppresses the change.
		{"not triggered", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBoundaryHarness(t, allow(boundaryVault, plugins.EffectDrift))
			prior := vaultSpec("full", "")
			prior.triggers = tc.triggers
			state := prior.state(t)
			h.arm.seed(t, state.ID.ValueString(), vaultRemote())
			// properties.sku.name is compared ignoring case.
			next := vaultSpec("full", "")
			next.body = strings.Replace(next.body, `"name":"standard"`, `"name":"Standard"`, 1)
			next.triggers = tc.triggers
			resp := h.plan(&state, next.config(t), nil)
			if got := replacesBody(resp); got != tc.wantReplace {
				t.Errorf("RequiresReplace contains body = %v, want %v; diagnostics %v", got, tc.wantReplace, resp.Diagnostics)
			}
		})
	}
}
