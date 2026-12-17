package storage

import (
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// StorageAccounts returns the plugin for Microsoft.Storage/storageAccounts.
// Its rules were confirmed live with API version 2025-06-01.
// largeFileSharesState is not ForceNew: the API disables it in place.
func StorageAccounts() plugins.Plugin {
	// Only these kinds have an access tier.
	hasAccessTier := plugins.OneOf("kind", "BlobStorage", "FileStorage", "StorageV2")
	return plugins.Plugin{
		Type:            "Microsoft.Storage/storageAccounts",
		Versions:        plugins.From("2023-05-01"),
		Enforce:         true,
		VerifiedThrough: "2025-06-01",
		Rules: plugins.Rules{
			Validate: map[string][]plugins.Check{
				"properties.networkAcls.ipRules[].value":                  {plugins.IPv4OrCIDR(plugins.MaxPrefix(30), plugins.PublicOnly())},
				"properties.networkAcls.virtualNetworkRules[].id":         {plugins.ResourceID("Microsoft.Network/virtualNetworks/subnets")},
				"properties.networkAcls.resourceAccessRules[].resourceId": {plugins.ResourceID()},
				// Azure accepts and stores a tenant ID or domain GUID that is
				// not a UUID, so these only warn.
				"properties.networkAcls.resourceAccessRules[].tenantId": {plugins.AsWarning(plugins.UUID)},
				"properties.encryption.identity.userAssignedIdentity": {
					plugins.ResourceID("Microsoft.ManagedIdentity/userAssignedIdentities"),
				},
				"properties.encryption.keyvaultproperties.keyvaulturi":                                  {plugins.URL("https")},
				"properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainGuid": {plugins.AsWarning(plugins.UUID)},
				"kind":                                         {plugins.KnownValues()},
				"sku.name":                                     {plugins.KnownValues()},
				"properties.allowedCopyScope":                  {plugins.KnownValues()},
				"properties.dnsEndpointType":                   {plugins.KnownValues()},
				"properties.minimumTlsVersion":                 {plugins.KnownValues()},
				"properties.networkAcls.bypass":                {plugins.DelimitedKnownValues(",")},
				"properties.publicNetworkAccess":               {plugins.KnownValues()},
				"properties.routingPreference.routingChoice":   {plugins.KnownValues()},
				"properties.sasPolicy.expirationAction":        {plugins.KnownValues()},
				"properties.encryption.services.queue.keyType": {plugins.KnownValues()},
				"properties.encryption.services.table.keyType": {plugins.KnownValues()},
				"properties.immutableStorageWithVersioning.immutabilityPolicy.state":       {plugins.KnownValues()},
				"properties.azureFilesIdentityBasedAuthentication.defaultSharePermission":  {plugins.KnownValues()},
				"properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions": {plugins.KnownValues()},
			},
			// Azure's values when the property is omitted.
			Defaults: map[string]any{
				"properties.dnsEndpointType":                            "Standard",
				"properties.encryption.requireInfrastructureEncryption": false,
				"properties.encryption.services.queue.keyType":          "Service",
				"properties.encryption.services.table.keyType":          "Service",
				"properties.isHnsEnabled":                               false,
				"properties.isNfsV3Enabled":                             false,
			},
			ForceNew: []string{
				"extendedLocation.name",
				"properties.isHnsEnabled",
				"properties.isNfsV3Enabled",
				"properties.dnsEndpointType",
				"properties.encryption.requireInfrastructureEncryption",
				"properties.encryption.services.queue.keyType",
				"properties.encryption.services.table.keyType",
			},
			Requirements: append([]plugins.Requirement{
				{
					Path:    "properties.accessTier",
					When:    plugins.Present("properties.accessTier"),
					Then:    hasAccessTier,
					Message: "cannot be set when `kind` is \"{kind}\": it is only available for kinds [BlobStorage, FileStorage, StorageV2]",
				},
				{
					Path:    "properties.isHnsEnabled",
					When:    plugins.Equal("properties.isHnsEnabled", true),
					Then:    plugins.OneOf("kind", "BlobStorage", "BlockBlobStorage", "StorageV2"),
					Message: "cannot be true when `kind` is \"{kind}\": hierarchical namespace is only available for kinds [BlobStorage, BlockBlobStorage, StorageV2]",
				},
				{
					ID:      "requirement:properties.isNfsV3Enabled:hns",
					Path:    "properties.isNfsV3Enabled",
					When:    plugins.Equal("properties.isNfsV3Enabled", true),
					Then:    plugins.Equal("properties.isHnsEnabled", true),
					Message: "cannot be true unless `properties.isHnsEnabled` is true",
				},
				{
					ID:   "requirement:properties.isNfsV3Enabled:account",
					Path: "properties.isNfsV3Enabled",
					When: plugins.Equal("properties.isNfsV3Enabled", true),
					Then: plugins.Or(
						plugins.And(plugins.HasPrefix("sku.name", "Standard_"), plugins.OneOf("kind", "StorageV2")),
						plugins.And(plugins.HasPrefix("sku.name", "Premium_"), plugins.OneOf("kind", "BlockBlobStorage")),
					),
					Message: "cannot be true for a {sku.name} {kind} account: NFSv3 needs a Standard StorageV2 or a Premium BlockBlobStorage account",
				},
				{
					ID:      "requirement:properties.enableExtendedGroups:nfs",
					Path:    "properties.enableExtendedGroups",
					When:    plugins.Equal("properties.enableExtendedGroups", true),
					Then:    plugins.Equal("properties.isNfsV3Enabled", true),
					Message: "cannot be true unless `properties.isNfsV3Enabled` is true",
				},
				{
					ID:       "requirement:properties.enableExtendedGroups:https",
					Path:     "properties.enableExtendedGroups",
					When:     plugins.Equal("properties.enableExtendedGroups", true),
					Then:     plugins.Equal("properties.supportsHttpsTrafficOnly", false),
					Message:  "should not be true unless `properties.supportsHttpsTrafficOnly` is false (it defaults to true): Azure accepts the combination, but NFSv3 needs secure transfer disabled",
					Severity: plugins.Warning,
				},
				{
					Path:    "properties.largeFileSharesState",
					When:    plugins.Equal("properties.largeFileSharesState", "Enabled"),
					Then:    plugins.OneOf("kind", "FileStorage", "StorageV2"),
					Message: "cannot be Enabled when `kind` is \"{kind}\": large file shares are only available for kinds [FileStorage, StorageV2]",
				},
				{
					Path: "properties.encryption.requireInfrastructureEncryption",
					When: plugins.Equal("properties.encryption.requireInfrastructureEncryption", true),
					Then: plugins.Or(
						plugins.OneOf("kind", "StorageV2"),
						plugins.And(plugins.HasPrefix("sku.name", "Premium_"), plugins.OneOf("kind", "BlockBlobStorage", "FileStorage")),
					),
					Message: "cannot be true for a {sku.name} {kind} account: infrastructure encryption needs a StorageV2 account, or a Premium BlockBlobStorage or FileStorage account",
				},
				{
					Path:    "properties.encryption.services.queue.keyType",
					When:    plugins.Equal("properties.encryption.services.queue.keyType", "Account"),
					Then:    plugins.Not(plugins.OneOf("kind", "Storage")),
					Message: "cannot be Account when `kind` is \"Storage\"",
				},
				{
					Path:    "properties.encryption.services.table.keyType",
					When:    plugins.Equal("properties.encryption.services.table.keyType", "Account"),
					Then:    plugins.Not(plugins.OneOf("kind", "Storage")),
					Message: "cannot be Account when `kind` is \"Storage\"",
				},
				{
					Path:    "properties.encryption.keySource",
					When:    plugins.Equal("properties.encryption.keySource", "Microsoft.Keyvault"),
					Then:    plugins.Or(plugins.OneOf("kind", "StorageV2"), plugins.HasPrefix("sku.name", "Premium_")),
					Message: "cannot be Microsoft.Keyvault for a {sku.name} {kind} account: customer-managed keys need a StorageV2 account or a Premium account",
				},
				{
					Path:    "properties.encryption.identity.userAssignedIdentity",
					When:    plugins.Present("properties.encryption.identity.userAssignedIdentity"),
					Then:    plugins.OneOf("identity.type", "UserAssigned", "SystemAssigned,UserAssigned", "SystemAssigned, UserAssigned"),
					Message: "requires `identity.type` to include UserAssigned, got \"{identity.type}\"",
				},
			}, plugins.RequiredWhen(
				plugins.Equal("properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions", "AD"),
				"must be set when `properties.azureFilesIdentityBasedAuthentication.directoryServiceOptions` is AD",
				"properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainName",
				"properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainGuid",
				"properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.azureStorageSid",
				"properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainSid",
				"properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.forestName",
				"properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.netBiosDomainName",
			)...),
			Transitions: map[string][]plugins.Transition{
				"kind": {
					{From: plugins.Unset, Outcome: plugins.Allow},
					{To: plugins.IsUnknownValue, Outcome: plugins.Replace,
						Message: "may change, which requires replacing the resource unless it is an upgrade from Storage or BlobStorage to StorageV2"},
					{To: plugins.Is("Storage", "BlobStorage"), Outcome: plugins.Reject,
						Message: "cannot change from {from} to {to}: Azure has retired the {to} kind and no longer provisions it"},
					{From: plugins.Is("Storage", "BlobStorage"), To: plugins.Is("StorageV2"), Outcome: plugins.Allow},
					{Outcome: plugins.Replace,
						Message: "cannot change from {from} to {to} in place, so the resource must be replaced"},
				},
				"properties.immutableStorageWithVersioning.immutabilityPolicy.state": {
					{To: plugins.IsUnknownValue, Outcome: plugins.Allow},
					{From: plugins.Unset, To: plugins.IsNot("Disabled", "Unlocked"), Outcome: plugins.Reject,
						Message: "must be Disabled or Unlocked when the policy is first set, got \"{to}\"; set Unlocked first, then Locked"},
					{From: plugins.Is("Locked"), Outcome: plugins.Replace,
						Message: "cannot change from Locked to {to} in place, so the resource must be replaced"},
					{From: plugins.IsNot("Unlocked"), To: plugins.Is("Locked"), Outcome: plugins.Reject,
						Message: "cannot change from {from} to Locked: only an Unlocked policy can be locked"},
				},
				"properties.sasPolicy": {
					{To: plugins.Removed, Outcome: plugins.Warn,
						Message: "is removed from the configuration, but Azure keeps the existing SAS policy: it cannot be removed once set"},
				},
			},
			// Azure still accepts and stores TLS1_0 and TLS1_1, and new
			// accounts default to TLS1_0, so the retirement only warns.
			Retired: []plugins.Retirement{{
				Path:     "properties.minimumTlsVersion",
				Values:   []string{"TLS1_0", "TLS1_1"},
				Message:  "Azure Storage no longer supports TLS 1.0 and 1.1; use TLS1_2",
				Severity: plugins.Warning,
			}},
			CustomizeDiff: []plugins.CustomRule{{
				ID:      "sku_change",
				Path:    accountSkuNamePath,
				Summary: "a tier change, or a replication change across the zonal boundary, replaces the account",
				Replace: true,
				Check:   checkAccountSkuChange,
			}},
			OmitOnUpdate: []plugins.RequestRule{{
				Path: "properties.encryption.requireInfrastructureEncryption",
				Evidence: "seen live with API version 2025-06-01: an update that sends the property is rejected as read-only " +
					"when the account was created without it, even with Azure's value false, and an update that omits it keeps Azure's value; " +
					"an update that sends a changed value is rejected as read-only; an update that sends null is accepted and leaves the property unset " +
					"when the account was created without it, and is rejected as read-only when the account was created with it",
				// A change is sent, so Azure rejects it instead of the update
				// dropping it when ForceNew does not replace the account.
				SendChanges: true,
			}},
			Equivalent: map[string]plugins.Equivalence{
				"properties.networkAcls.bypass": plugins.CSVSetIgnoreCase(","),
				"extendedLocation.name":         plugins.Location,
			},
		},
	}
}

const accountSkuNamePath = "sku.name"

// checkAccountSkuChange replaces the account when the tier changes, or when the
// replication crosses the zonal boundary. Azure rejects a zonal change in an
// update (seen live with API version 2025-06-01: LRS to ZRS is rejected with
// InvalidValuesForRequestParameters); it migrates one only through the
// customer-initiated migration action.
func checkAccountSkuChange(d plugins.Diff) plugins.DiffResult {
	replace := func(format string, args ...any) plugins.DiffResult {
		return plugins.DiffResult{Replace: []plugins.Finding{plugins.Findingf(accountSkuNamePath, format, args...)}}
	}
	priorTier, priorReplication, had := accountSkuParts(d.Prior)
	if !had {
		return plugins.DiffResult{}
	}
	if plugins.IsUnknownAt(d.Planned, accountSkuNamePath) {
		return replace("may change tier or replication, which can require replacing the resource")
	}
	tier, replication, set := accountSkuParts(d.Planned)
	if !set {
		return plugins.DiffResult{}
	}
	if !strings.EqualFold(priorTier, tier) {
		return replace("cannot change the tier from %s to %s in place, so the resource must be replaced", priorTier, tier)
	}
	from, to := strings.ToUpper(priorReplication), strings.ToUpper(replication)
	isZonal := func(r string) bool { return strings.Contains(r, "ZRS") }
	if isZonal(from) != isZonal(to) {
		return replace("cannot change the replication from %s to %s in place (Azure migrates it only through the startAccountMigration action), so the resource must be replaced",
			priorReplication, replication)
	}
	return plugins.DiffResult{}
}

// accountSkuParts splits sku.name, e.g. "Standard_RAGZRS", into tier and
// replication.
func accountSkuParts(doc map[string]any) (tier, replication string, ok bool) {
	name, ok := plugins.String(doc, accountSkuNamePath)
	if !ok {
		return "", "", false
	}
	return strings.Cut(name, "_")
}
