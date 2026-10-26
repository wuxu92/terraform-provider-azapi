package storage_test

import (
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/storage"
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

func TestStorageAccountValidate(t *testing.T) {
	p := accountPlugin(t)
	withIP := func(ip string) map[string]any {
		return account("StorageV2", "Standard_LRS", map[string]any{
			"networkAcls": map[string]any{"ipRules": []any{map[string]any{"value": ip}}},
		})
	}
	if f := p.Validate(withIP("203.0.113.0/24")); len(f) != 0 {
		t.Fatalf("valid: unexpected findings %v", f)
	}
	cases := []struct {
		name     string
		doc      map[string]any
		wantPath string
	}{
		{"uppercase name", func() map[string]any { d := withIP("203.0.113.4"); d["name"] = "StDemo"; return d }(), "name"},
		{"name too short", func() map[string]any { d := withIP("203.0.113.4"); d["name"] = "st"; return d }(), "name"},
		{"private ip", withIP("10.0.0.1"), "properties.networkAcls.ipRules[0].value"},
		{"prefix too long", withIP("203.0.113.0/31"), "properties.networkAcls.ipRules[0].value"},
		{"ipv6", withIP("2001:db8::/32"), "properties.networkAcls.ipRules[0].value"},
	}
	for _, c := range cases {
		f := p.Validate(c.doc)
		if len(f) != 1 || f[0].Path != c.wantPath {
			t.Errorf("%s: findings = %v, want one at %s", c.name, f, c.wantPath)
		}
	}
}

func TestStorageAccountCombinations(t *testing.T) {
	p := accountPlugin(t)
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
		{"large shares disabled on create", account("StorageV2", "Standard_LRS", map[string]any{"largeFileSharesState": "Disabled"}), "properties.largeFileSharesState"},
		{"extended groups default https", account("StorageV2", "Standard_LRS", map[string]any{"isHnsEnabled": true, "isNfsV3Enabled": true, "enableExtendedGroups": true}), "properties.enableExtendedGroups"},
		{"immutability created locked", account("StorageV2", "Standard_LRS", map[string]any{"immutableStorageWithVersioning": map[string]any{"enabled": true, "immutabilityPolicy": map[string]any{"state": "Locked"}}}), "properties.immutableStorageWithVersioning.immutabilityPolicy.state"},
		{"queue account key on Storage", account("Storage", "Standard_LRS", map[string]any{"encryption": map[string]any{"services": map[string]any{"queue": map[string]any{"keyType": "Account"}}}}), "properties.encryption.services.queue.keyType"},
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
		name            string
		prior, planned  map[string]any
		replace, reject bool
	}{
		{"create", nil, plain("StorageV2", "Standard_LRS"), false, false},
		{"unchanged", plain("StorageV2", "Standard_LRS"), plain("StorageV2", "Standard_LRS"), false, false},
		{"kind upgrade", plain("Storage", "Standard_LRS"), plain("StorageV2", "Standard_LRS"), false, false},
		{"kind to BlockBlobStorage", plain("StorageV2", "Premium_LRS"), plain("BlockBlobStorage", "Premium_LRS"), true, false},
		{"kind to retired", plain("StorageV2", "Standard_LRS"), plain("BlobStorage", "Standard_LRS"), false, true},
		{"tier change", plain("StorageV2", "Standard_LRS"), plain("StorageV2", "Premium_LRS"), true, false},
		{"replication LRS to ZRS", plain("StorageV2", "Standard_LRS"), plain("StorageV2", "Standard_ZRS"), false, false},
		{"replication LRS to GRS", plain("StorageV2", "Standard_LRS"), plain("StorageV2", "Standard_GRS"), false, false},
		{"replication LRS to GZRS", plain("StorageV2", "Standard_LRS"), plain("StorageV2", "Standard_GZRS"), true, false},
		{"sku unknown", plain("StorageV2", "Standard_LRS"), func() map[string]any {
			d := plain("StorageV2", "")
			d["sku"] = map[string]any{"name": plugins.Unknown}
			return d
		}(), true, false},
		{"hns changed", account("StorageV2", "Standard_LRS", map[string]any{"isHnsEnabled": false}), account("StorageV2", "Standard_LRS", map[string]any{"isHnsEnabled": true}), true, false},
		{"hns unknown", account("StorageV2", "Standard_LRS", map[string]any{"isHnsEnabled": false}), account("StorageV2", "Standard_LRS", map[string]any{"isHnsEnabled": plugins.Unknown}), true, false},
		{"unlocked to locked", immut("Unlocked"), immut("Locked"), false, false},
		{"disabled to locked", immut("Disabled"), immut("Locked"), false, true},
		{"locked to unlocked", immut("Locked"), immut("Unlocked"), true, false},
		{"large shares enabled to disabled",
			account("StorageV2", "Standard_LRS", map[string]any{"largeFileSharesState": "Enabled"}),
			account("StorageV2", "Standard_LRS", map[string]any{"largeFileSharesState": "Disabled"}), true, false},
	}
	for _, c := range cases {
		got := p.PlanDiff(plugins.Diff{Prior: c.prior, Planned: c.planned})
		if (len(got.Replace) != 0) != c.replace || (len(got.Findings) != 0) != c.reject {
			t.Errorf("%s: PlanDiff = %+v, want replace=%v reject=%v", c.name, got, c.replace, c.reject)
		}
	}
}
