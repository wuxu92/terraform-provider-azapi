package storage_test

import (
	"reflect"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/azure"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/storage"
	"github.com/Azure/terraform-provider-azapi/utils"
)

func accountPlugin(t *testing.T) *plugins.Plugin {
	t.Helper()
	r, err := plugins.NewRegistry(storage.StorageAccounts())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	p := r.Lookup("Microsoft.Storage/storageAccounts", "2025-06-01")
	if p == nil {
		t.Fatal("plugin not found")
	}
	return p
}

func account(kind, sku string, properties map[string]any) map[string]any {
	return map[string]any{
		"name": "stdemo01", "location": "eastus2",
		"kind": kind, "sku": map[string]any{"name": sku},
		"properties": properties,
	}
}

const subnetID = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Network/virtualNetworks/vnet/subnets/default"

func TestStorageAccountValidate(t *testing.T) {
	p := accountPlugin(t)
	withIP := func(ip string) map[string]any {
		return account("StorageV2", "Standard_LRS", map[string]any{
			"networkAcls": map[string]any{"ipRules": []any{map[string]any{"value": ip}}},
		})
	}
	def, err := azure.GetResourceDefinition("Microsoft.Storage/storageAccounts", "2025-06-01")
	if err != nil || def == nil {
		t.Fatalf("loading definition: %v", err)
	}
	if f := p.Validate(withIP("203.0.113.0/24"), def); len(f) != 0 {
		t.Fatalf("valid: unexpected findings %v", f)
	}
	cases := []struct {
		name     string
		doc      map[string]any
		wantPath string
	}{
		{"private ip", withIP("10.0.0.1"), "properties.networkAcls.ipRules[0].value"},
		{"prefix too long", withIP("203.0.113.0/31"), "properties.networkAcls.ipRules[0].value"},
		{"ipv6", withIP("2001:db8::/32"), "properties.networkAcls.ipRules[0].value"},
		{"virtual network rule not a subnet", account("StorageV2", "Standard_LRS", map[string]any{
			"networkAcls": map[string]any{"virtualNetworkRules": []any{map[string]any{"id": "not-an-id"}}},
		}), "properties.networkAcls.virtualNetworkRules[0].id"},
		{"key vault uri not https", account("StorageV2", "Standard_LRS", map[string]any{
			"encryption": map[string]any{"keyvaultproperties": map[string]any{"keyvaulturi": "http://kv.vault.azure.net"}},
		}), "properties.encryption.keyvaultproperties.keyvaulturi"},
		{"identity not a user-assigned identity", account("StorageV2", "Standard_LRS", map[string]any{
			"encryption": map[string]any{"identity": map[string]any{"userAssignedIdentity": subnetID}},
		}), "properties.encryption.identity.userAssignedIdentity"},
		{"unknown sku", account("StorageV2", "Standard_XRS", map[string]any{}), "sku.name"},
		{"unknown bypass token", account("StorageV2", "Standard_LRS", map[string]any{
			"networkAcls": map[string]any{"bypass": "AzureServices, Everything"},
		}), "properties.networkAcls.bypass"},
	}
	for _, c := range cases {
		f := p.Validate(c.doc, def)
		if len(f) != 1 || f[0].Path != c.wantPath {
			t.Errorf("%s: findings = %v, want one at %s", c.name, f, c.wantPath)
		}
	}
}

func TestStorageAccountCombinations(t *testing.T) {
	p := accountPlugin(t)
	withUAI := func(identityType string) map[string]any {
		d := account("StorageV2", "Standard_LRS", map[string]any{
			"encryption": map[string]any{"identity": map[string]any{"userAssignedIdentity": "/subscriptions/x/resourceGroups/rg/providers/Microsoft.ManagedIdentity/userAssignedIdentities/id"}},
		})
		d["identity"] = map[string]any{"type": identityType}
		return d
	}
	cases := []struct {
		name     string
		doc      map[string]any
		wantPath string // empty: no findings
	}{
		{"valid nfs", account("StorageV2", "Standard_LRS", map[string]any{"isHnsEnabled": true, "isNfsV3Enabled": true}), ""},
		{"hns on FileStorage", account("FileStorage", "Premium_LRS", map[string]any{"isHnsEnabled": true}), "properties.isHnsEnabled"},
		{"nfs without hns", account("StorageV2", "Standard_LRS", map[string]any{"isNfsV3Enabled": true}), "properties.isNfsV3Enabled"},
		{"nfs unknown hns", account("StorageV2", "Standard_LRS", map[string]any{"isHnsEnabled": plugins.Unknown, "isNfsV3Enabled": true}), ""},
		{"access tier on BlockBlobStorage", account("BlockBlobStorage", "Premium_LRS", map[string]any{"accessTier": "Hot"}), "properties.accessTier"},
		{"large shares on BlockBlobStorage", account("BlockBlobStorage", "Premium_LRS", map[string]any{"largeFileSharesState": "Enabled"}), "properties.largeFileSharesState"},
		{"extended groups default https", account("StorageV2", "Standard_LRS", map[string]any{"isHnsEnabled": true, "isNfsV3Enabled": true, "enableExtendedGroups": true}), "properties.enableExtendedGroups"},
		{"immutability created locked", account("StorageV2", "Standard_LRS", map[string]any{"immutableStorageWithVersioning": map[string]any{"enabled": true, "immutabilityPolicy": map[string]any{"state": "Locked"}}}), "properties.immutableStorageWithVersioning.immutabilityPolicy.state"},
		{"queue account key on Storage", account("Storage", "Standard_LRS", map[string]any{"encryption": map[string]any{"services": map[string]any{"queue": map[string]any{"keyType": "Account"}}}}), "properties.encryption.services.queue.keyType"},
		{"customer-managed key on Standard BlobStorage", account("BlobStorage", "Standard_LRS", map[string]any{"encryption": map[string]any{"keySource": "Microsoft.Keyvault"}}), "properties.encryption.keySource"},
		{"customer-managed key on Premium BlockBlobStorage", account("BlockBlobStorage", "Premium_LRS", map[string]any{"encryption": map[string]any{"keySource": "Microsoft.Keyvault"}}), ""},
		{"user-assigned key identity without user-assigned identity", withUAI("SystemAssigned"), "properties.encryption.identity.userAssignedIdentity"},
		{"user-assigned key identity", withUAI("SystemAssigned, UserAssigned"), ""},
		{"AD without domain properties", account("StorageV2", "Standard_LRS", map[string]any{"azureFilesIdentityBasedAuthentication": map[string]any{
			"directoryServiceOptions": "AD",
			"activeDirectoryProperties": map[string]any{
				"domainName": "corp.example.com", "domainGuid": "aebfc118-9fa9-4732-a21f-d98e41a77ae1", "azureStorageSid": "S-1",
				"domainSid": "S-2", "forestName": "corp.example.com",
			},
		}}), "properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.netBiosDomainName"},
		{"retired TLS on create", account("StorageV2", "Standard_LRS", map[string]any{"minimumTlsVersion": "TLS1_0"}), "properties.minimumTlsVersion"},
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Planned: c.doc})
		if c.wantPath == "" {
			if len(got.Findings) != 0 {
				t.Errorf("%s: unexpected findings %v", c.name, got.Findings)
			}
			continue
		}
		if len(got.Findings) != 1 || got.Findings[0].Path != c.wantPath {
			t.Errorf("%s: findings = %v, want one at %s", c.name, got.Findings, c.wantPath)
		}
	}
}

func TestStorageAccountPlanDiffUpdate(t *testing.T) {
	p := accountPlugin(t)
	immut := func(state any) map[string]any {
		return account("StorageV2", "Standard_LRS", map[string]any{"immutableStorageWithVersioning": map[string]any{"immutabilityPolicy": map[string]any{"state": state}}})
	}
	plain := func(kind, sku string) map[string]any { return account(kind, sku, map[string]any{}) }
	cases := []struct {
		name                  string
		prior, planned        map[string]any
		replace, reject, warn bool
	}{
		{"create", nil, plain("StorageV2", "Standard_LRS"), false, false, false},
		{"unchanged", plain("StorageV2", "Standard_LRS"), plain("StorageV2", "Standard_LRS"), false, false, false},
		{"kind upgrade from Storage", plain("Storage", "Standard_LRS"), plain("StorageV2", "Standard_LRS"), false, false, false},
		{"kind upgrade from BlobStorage", plain("BlobStorage", "Standard_LRS"), plain("StorageV2", "Standard_LRS"), false, false, false},
		{"kind to BlockBlobStorage", plain("StorageV2", "Premium_LRS"), plain("BlockBlobStorage", "Premium_LRS"), true, false, false},
		{"kind to retired", plain("StorageV2", "Standard_LRS"), plain("BlobStorage", "Standard_LRS"), false, true, false},
		{"tier change", plain("StorageV2", "Standard_LRS"), plain("StorageV2", "Premium_LRS"), true, false, false},
		{"replication LRS to ZRS", plain("StorageV2", "Standard_LRS"), plain("StorageV2", "Standard_ZRS"), false, false, false},
		{"replication LRS to GRS", plain("StorageV2", "Standard_LRS"), plain("StorageV2", "Standard_GRS"), false, false, false},
		{"replication LRS to GZRS", plain("StorageV2", "Standard_LRS"), plain("StorageV2", "Standard_GZRS"), true, false, false},
		{"sku unknown", plain("StorageV2", "Standard_LRS"), func() map[string]any {
			d := plain("StorageV2", "")
			d["sku"] = map[string]any{"name": plugins.Unknown}
			return d
		}(), true, false, false},
		{"hns changed", account("StorageV2", "Standard_LRS", map[string]any{"isHnsEnabled": false}), account("StorageV2", "Standard_LRS", map[string]any{"isHnsEnabled": true}), true, false, false},
		{"hns unknown", account("StorageV2", "Standard_LRS", map[string]any{"isHnsEnabled": false}), account("StorageV2", "Standard_LRS", map[string]any{"isHnsEnabled": plugins.Unknown}), true, false, false},
		{"hns removed keeps nfs valid",
			account("StorageV2", "Standard_LRS", map[string]any{"isHnsEnabled": true, "isNfsV3Enabled": true}),
			account("StorageV2", "Standard_LRS", map[string]any{"isNfsV3Enabled": true}), false, false, false},
		{"unlocked to locked", immut("Unlocked"), immut("Locked"), false, false, false},
		{"disabled to locked", immut("Disabled"), immut("Locked"), false, true, false},
		{"locked to unlocked", immut("Locked"), immut("Unlocked"), true, false, false},
		{"sas policy removed",
			account("StorageV2", "Standard_LRS", map[string]any{"sasPolicy": map[string]any{"sasExpirationPeriod": "1.00:00:00"}}),
			plain("StorageV2", "Standard_LRS"), false, false, true},
		{"retired TLS kept",
			account("StorageV2", "Standard_LRS", map[string]any{"minimumTlsVersion": "TLS1_0"}),
			account("StorageV2", "Standard_LRS", map[string]any{"minimumTlsVersion": "TLS1_0"}), false, false, true},
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Prior: c.prior, Planned: c.planned})
		var reject, warn bool
		for _, f := range got.Findings {
			reject = reject || f.Severity == plugins.Error
			warn = warn || f.Severity == plugins.Warning
		}
		if (len(got.Replace) != 0) != c.replace || reject != c.reject || warn != c.warn {
			t.Errorf("%s: PlanDiff = %+v, want replace=%v reject=%v warn=%v", c.name, got, c.replace, c.reject, c.warn)
		}
	}
}

// TestStorageAccountReplaceNewlyConfigured checks that configuring a property
// the state lacks replaces the account only when the change from the account's
// value needs it: the last read, else the API default.
func TestStorageAccountReplaceNewlyConfigured(t *testing.T) {
	p := accountPlugin(t)
	prior := account("StorageV2", "Standard_LRS", map[string]any{})
	encryption := func(infra bool) map[string]any {
		return map[string]any{"encryption": map[string]any{"requireInfrastructureEncryption": infra}}
	}
	cases := []struct {
		name                string
		planned, remoteProp map[string]any
		replace             bool
	}{
		{"hns as the default", map[string]any{"isHnsEnabled": false}, nil, false},
		{"dns endpoint as the default", map[string]any{"dnsEndpointType": "Standard"}, nil, false},
		{"dns endpoint as read", map[string]any{"dnsEndpointType": "AzureDnsZone"}, map[string]any{"dnsEndpointType": "AzureDnsZone"}, false},
		{"dns endpoint other than the default", map[string]any{"dnsEndpointType": "AzureDnsZone"}, nil, true},
		{"infrastructure encryption other than read", encryption(false), encryption(true), true},
	}
	for _, c := range cases {
		var remote map[string]any
		if c.remoteProp != nil {
			remote = p.RemoteDocument(account("StorageV2", "Standard_LRS", c.remoteProp))
		}
		got := p.PlanDiff(plugins.Diff{Prior: prior, Planned: account("StorageV2", "Standard_LRS", c.planned), Remote: remote})
		if (len(got.Replace) != 0) != c.replace {
			t.Errorf("%s: Replace = %v, want replace=%v", c.name, got.Replace, c.replace)
		}
	}
}

func TestStorageAccountPreparePut(t *testing.T) {
	p := accountPlugin(t)
	encryption := func(e map[string]any) map[string]any {
		return map[string]any{"properties": map[string]any{"encryption": e}}
	}
	remote := encryption(map[string]any{"keySource": "Microsoft.Storage", "requireInfrastructureEncryption": true})
	cases := []struct {
		name         string
		body, remote map[string]any
		want         map[string]any
	}{
		{"create is sent as configured", encryption(map[string]any{"keySource": "Microsoft.Storage"}), nil,
			encryption(map[string]any{"keySource": "Microsoft.Storage"})},
		{"update resends infrastructure encryption", encryption(map[string]any{"keySource": "Microsoft.Keyvault"}), remote,
			encryption(map[string]any{"keySource": "Microsoft.Keyvault", "requireInfrastructureEncryption": true})},
		{"configured infrastructure encryption wins", encryption(map[string]any{"requireInfrastructureEncryption": false}), remote,
			encryption(map[string]any{"requireInfrastructureEncryption": false})},
		{"update without encryption adds none", map[string]any{"properties": map[string]any{"allowBlobPublicAccess": false}}, remote,
			map[string]any{"properties": map[string]any{"allowBlobPublicAccess": false}}},
	}
	for _, c := range cases {
		p.PreparePut(&plugins.Put{Body: c.body, Update: c.remote != nil, Remote: c.remote})
		if !reflect.DeepEqual(c.body, c.want) {
			t.Errorf("%s: body = %v, want %v", c.name, c.body, c.want)
		}
	}
}

// TestStorageAccountAccessTier checks that a request for a kind with an access
// tier always carries one, which the API requires.
func TestStorageAccountAccessTier(t *testing.T) {
	p := accountPlugin(t)
	tier := func(body map[string]any) any {
		v, _ := plugins.Value(body, "properties.accessTier")
		return v
	}
	cool := account("StorageV2", "Standard_LRS", map[string]any{"accessTier": "Cool"})
	cases := []struct {
		name   string
		body   map[string]any
		remote map[string]any
		want   any
	}{
		{"StorageV2 create", account("StorageV2", "Standard_LRS", map[string]any{}), nil, "Hot"},
		{"BlobStorage create", account("BlobStorage", "Standard_LRS", map[string]any{}), nil, "Hot"},
		{"FileStorage create without properties", map[string]any{"kind": "FileStorage", "sku": map[string]any{"name": "Premium_LRS"}}, nil, "Hot"},
		{"BlockBlobStorage has no tier", account("BlockBlobStorage", "Premium_LRS", map[string]any{}), nil, nil},
		{"Storage has no tier", account("Storage", "Standard_LRS", map[string]any{}), nil, nil},
		{"configured tier wins", account("StorageV2", "Standard_LRS", map[string]any{"accessTier": "Cold"}), cool, "Cold"},
		{"update keeps the current tier", account("StorageV2", "Standard_LRS", map[string]any{}), cool, "Cool"},
		{"upgrade from Storage gets the default", account("StorageV2", "Standard_LRS", map[string]any{}), account("Storage", "Standard_LRS", map[string]any{}), "Hot"},
	}
	for _, c := range cases {
		p.PreparePut(&plugins.Put{Body: c.body, Update: c.remote != nil, Remote: c.remote})
		if got := tier(c.body); got != c.want {
			t.Errorf("%s: accessTier = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestStorageAccountDrift checks that bypass and extendedLocation values Azure
// writes differently from the configuration produce no difference.
func TestStorageAccountDrift(t *testing.T) {
	p := accountPlugin(t)
	config := map[string]any{
		"extendedLocation": map[string]any{"name": "West US 2"},
		"properties":       map[string]any{"networkAcls": map[string]any{"bypass": "Logging, Metrics, AzureServices"}},
	}
	remote := map[string]any{
		"extendedLocation": map[string]any{"name": "westus2"},
		"properties":       map[string]any{"networkAcls": map[string]any{"bypass": "AzureServices, Logging, Metrics"}},
	}
	if got := utils.UpdateObject(config, remote, utils.UpdateJsonOption{Equivalent: p.Equivalent}); !reflect.DeepEqual(got, config) {
		t.Errorf("UpdateObject = %v, want the configuration %v", got, config)
	}
	remote["properties"].(map[string]any)["networkAcls"].(map[string]any)["bypass"] = "AzureServices"
	if got := utils.UpdateObject(config, remote, utils.UpdateJsonOption{Equivalent: p.Equivalent}); reflect.DeepEqual(got, config) {
		t.Error("a different bypass set was treated as equivalent")
	}
}
