package storage

import (
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// StorageAccounts returns the plugin for Microsoft.Storage/storageAccounts.
//
// Rules port AzureRM's azurerm_storage_account validation (validate.StorageAccountIpRule,
// the subnet, resource access rule, customer-managed key and Active Directory
// arguments, the ForceNew schema attributes, the CustomizeDiff for account_kind,
// account_tier, account_replication_type, access_tier, is_hns_enabled and
// immutability_policy.state, the create-time checks for nfsv3_enabled,
// infrastructure_encryption_enabled, large_file_share_enabled, the queue/table
// encryption key types, customer_managed_key and azure_files_authentication,
// the access_tier sent as Hot on create and as the current tier on update,
// the update that resends requireInfrastructureEncryption, the sas_policy that
// cannot be removed, the TLS versions AzureRM no longer accepts, and the
// case-insensitive bypass comparison of its read) and the azapi typed storage
// account ModifyPlan (enableExtendedGroups). API errors quoted by AzureRM:
//   - an immutability policy created as Locked, or Locked from Disabled:
//     "Storage account immutability policy state can be set to \"Unlocked, Disabled\""
//   - a change away from Locked: "The immutability policy state cannot be
//     changed once Locked"
//
// AzureRM's ForceNew of large_file_share_enabled from true to false is not
// ported: in October 2026 the API (2025-06-01) disabled large file shares in
// place and accepted Disabled on create, although the API spec says they
// cannot be disabled once enabled.
//
// The properties AzureRM limits to the SDK's enum values are limited to the
// values the API version's definition declares.
//
// The rules have not been confirmed against the live API, so the plugin is
// advisory: its findings are warnings. Its replacements, which follow
// AzureRM's ForceNew attributes and CustomizeDiff, are planned.
func StorageAccounts() plugins.Plugin {
	// Only these kinds have an access tier, and the API requires it for them.
	hasAccessTier := plugins.OneOf("kind", "BlobStorage", "FileStorage", "StorageV2")
	return plugins.Plugin{
		Type:     "Microsoft.Storage/storageAccounts",
		Versions: plugins.From("2023-05-01"),
		Enforce:  true,
		Rules: plugins.Rules{
			Validate: map[string][]plugins.Check{
				"properties.networkAcls.ipRules[].value":                  {plugins.IPv4OrCIDR(plugins.MaxPrefix(30), plugins.PublicOnly())},
				"properties.networkAcls.virtualNetworkRules[].id":         {plugins.ResourceID("Microsoft.Network/virtualNetworks/subnets")},
				"properties.networkAcls.resourceAccessRules[].resourceId": {plugins.ResourceID()},
				"properties.networkAcls.resourceAccessRules[].tenantId":   {plugins.UUID},
				"properties.encryption.identity.userAssignedIdentity": {
					plugins.ResourceID("Microsoft.ManagedIdentity/userAssignedIdentities"),
				},
				"properties.encryption.keyvaultproperties.keyvaulturi":                                  {plugins.URL("https")},
				"properties.azureFilesIdentityBasedAuthentication.activeDirectoryProperties.domainGuid": {plugins.UUID},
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
			// The values Azure uses when the property is omitted (AzureRM's schema
			// defaults). Conditions read them, and ForceNew compares with them
			// when neither the state nor the last read has the property.
			Defaults: map[string]any{
				"properties.dnsEndpointType":                            "Standard",
				"properties.encryption.requireInfrastructureEncryption": false,
				"properties.encryption.services.queue.keyType":          "Service",
				"properties.encryption.services.table.keyType":          "Service",
				"properties.isHnsEnabled":                               false,
				"properties.isNfsV3Enabled":                             false,
				"properties.supportsHttpsTrafficOnly":                   true,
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
					Path:    "properties.isNfsV3Enabled",
					When:    plugins.Equal("properties.isNfsV3Enabled", true),
					Then:    plugins.Equal("properties.isHnsEnabled", true),
					Message: "cannot be true unless `properties.isHnsEnabled` is true",
				},
				{
					Path: "properties.isNfsV3Enabled",
					When: plugins.Equal("properties.isNfsV3Enabled", true),
					Then: plugins.Or(
						plugins.And(plugins.HasPrefix("sku.name", "Standard_"), plugins.OneOf("kind", "StorageV2")),
						plugins.And(plugins.HasPrefix("sku.name", "Premium_"), plugins.OneOf("kind", "BlockBlobStorage")),
					),
					Message: "cannot be true for a {sku.name} {kind} account: NFSv3 needs a Standard StorageV2 or a Premium BlockBlobStorage account",
				},
				{
					Path:    "properties.enableExtendedGroups",
					When:    plugins.Equal("properties.enableExtendedGroups", true),
					Then:    plugins.Equal("properties.isNfsV3Enabled", true),
					Message: "cannot be true unless `properties.isNfsV3Enabled` is true",
				},
				{
					Path:    "properties.enableExtendedGroups",
					When:    plugins.Equal("properties.enableExtendedGroups", true),
					Then:    plugins.Equal("properties.supportsHttpsTrafficOnly", false),
					Message: "cannot be true unless `properties.supportsHttpsTrafficOnly` is false (it defaults to true)",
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
				// Storage and BlobStorage upgrade to StorageV2 in place, and Azure no
				// longer provisions the retired Storage and BlobStorage kinds.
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
				// A new policy starts Disabled or Unlocked, only Unlocked can become
				// Locked, and a Locked policy cannot change, so leaving Locked needs a
				// new account.
				"properties.immutableStorageWithVersioning.immutabilityPolicy.state": {
					{To: plugins.IsUnknownValue, Outcome: plugins.Allow},
					{From: plugins.Unset, To: plugins.IsNot("Disabled", "Unlocked"), Outcome: plugins.Reject,
						Message: "must be Disabled or Unlocked when the policy is first set, got \"{to}\"; set Unlocked first, then Locked"},
					{From: plugins.Unset, Outcome: plugins.Allow},
					{From: plugins.Is("Locked"), Outcome: plugins.Replace,
						Message: "cannot change from Locked to {to} in place, so the resource must be replaced"},
					{From: plugins.IsNot("Unlocked"), To: plugins.Is("Locked"), Outcome: plugins.Reject,
						Message: "cannot change from {from} to Locked: only an Unlocked policy can be locked"},
				},
				// An update request without the policy leaves it in place.
				"properties.sasPolicy": {
					{To: plugins.Removed, Outcome: plugins.Warn,
						Message: "is removed from the configuration, but Azure keeps the existing SAS policy: it cannot be removed once set"},
				},
			},
			Retired: []plugins.Retirement{{
				Path:    "properties.minimumTlsVersion",
				Values:  []string{"TLS1_0", "TLS1_1"},
				Message: "Azure Storage no longer supports TLS 1.0 and 1.1; use TLS1_2",
			}},
			CustomizeDiff: checkAccountSkuChange,
			// The API rejects a request without accessTier for the kinds that
			// have one. As AzureRM does, a new account gets Hot and an update
			// resends the account's current tier.
			PutDefaults: []plugins.PutDefault{{Path: "properties.accessTier", Value: "Hot", When: hasAccessTier}},
			// An update that sends the encryption object must resend
			// requireInfrastructureEncryption, or the API rejects it.
			KeepRemote: []string{"properties.encryption.requireInfrastructureEncryption"},
			Equivalent: map[string]plugins.Equivalence{
				"properties.networkAcls.bypass": plugins.CSVSetIgnoreCase(","),
				"extendedLocation.name":         plugins.Location,
			},
		},
	}
}

// accountSkuNamePath is read by checkAccountSkuChange, which the resolve gate
// does not cover.
const accountSkuNamePath = "sku.name"

// accountZonalMigrationPairs lists the replication changes that Azure migrates
// in place across the zonal boundary; any other zonal change needs a new
// account.
var accountZonalMigrationPairs = map[string]string{
	"LRS": "ZRS", "GRS": "GZRS", "RAGRS": "RAGZRS",
	"ZRS": "LRS", "GZRS": "GRS", "RAGZRS": "RAGRS",
}

// checkAccountSkuChange replaces the account when the tier (Standard/Premium)
// changes, or when the replication crosses the zonal boundary other than to its
// migration pair (LRS<->ZRS, GRS<->GZRS, RAGRS<->RAGZRS). It is custom code
// because both rules compare parts of sku.name across prior and planned.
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
	if pair, known := accountZonalMigrationPairs[from]; known && from != to && isZonal(from) != isZonal(to) && pair != to {
		return replace("cannot change the replication from %s to %s in place (only %s is migrated in place), so the resource must be replaced",
			priorReplication, replication, pair)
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
