// Package storage holds the resource plugins for Microsoft.Storage types.
package storage

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// StorageAccounts returns the plugin for Microsoft.Storage/storageAccounts.
//
// Rules port AzureRM's azurerm_storage_account validation (validate.StorageAccountName,
// validate.StorageAccountIpRule, the ForceNew schema attributes, the
// CustomizeDiff for account_kind, account_tier, account_replication_type,
// large_file_share_enabled, access_tier, is_hns_enabled and
// immutability_policy.state, and the create-time checks for nfsv3_enabled,
// infrastructure_encryption_enabled, large_file_share_enabled and the
// queue/table encryption key types) and the azapi typed storage account
// ModifyPlan (enableExtendedGroups). API errors quoted by AzureRM:
//   - largeFileSharesState = Disabled on create: "The value 'Disabled' is not
//     allowed for property largeFileSharesState"
//   - an immutability policy created as Locked, or Locked from Disabled:
//     "Storage account immutability policy state can be set to \"Unlocked, Disabled\""
//   - a change away from Locked: "The immutability policy state cannot be
//     changed once Locked"
//
// The rules have not been confirmed against the live API, so the plugin is
// advisory.
func StorageAccounts() plugins.Plugin {
	return plugins.Plugin{
		Type:     "Microsoft.Storage/storageAccounts",
		Versions: plugins.From("2023-05-01"),
		Enforce:  false,
		Rules: plugins.Rules{
			Validate: map[string][]plugins.Check{
				"name": {
					plugins.StringMatch(`^[a-z0-9]{3,24}$`,
						"must be between 3 and 24 characters long and contain only lowercase letters and digits"),
				},
				"properties.networkAcls.ipRules[].value": {accountIPRuleIsPublicIPv4},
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
			Requirements: []plugins.Requirement{
				{
					Path:    "properties.accessTier",
					When:    plugins.Present("properties.accessTier"),
					Then:    plugins.OneOf("kind", "BlobStorage", "FileStorage", "StorageV2"),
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
					Then:    plugins.EqualWithDefault("properties.isHnsEnabled", true, false),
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
					Then:    plugins.EqualWithDefault("properties.isNfsV3Enabled", true, false),
					Message: "cannot be true unless `properties.isNfsV3Enabled` is true",
				},
				{
					Path:    "properties.enableExtendedGroups",
					When:    plugins.Equal("properties.enableExtendedGroups", true),
					Then:    plugins.EqualWithDefault("properties.supportsHttpsTrafficOnly", false, true),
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
			},
			Transitions: map[string][]plugins.Transition{
				// Only the in-place upgrade from Storage to StorageV2 is allowed, and
				// Azure no longer provisions the retired Storage and BlobStorage kinds.
				"kind": {
					{From: plugins.Unset, Outcome: plugins.Allow},
					{To: plugins.IsUnknownValue, Outcome: plugins.Replace,
						Message: "may change, which requires replacing the resource unless it is an upgrade from Storage to StorageV2"},
					{To: plugins.Is("Storage", "BlobStorage"), Outcome: plugins.Reject,
						Message: "cannot change from {from} to {to}: Azure has retired the {to} kind and no longer provisions it"},
					{From: plugins.Is("Storage"), To: plugins.Is("StorageV2"), Outcome: plugins.Allow},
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
				// The API never accepts Disabled once large file shares are enabled.
				"properties.largeFileSharesState": {
					{From: plugins.Creating, To: plugins.Is("Disabled"), Outcome: plugins.Reject,
						Message: "cannot be Disabled when the account is created; omit the property to leave large file shares disabled"},
					{From: plugins.Is("Enabled"), To: plugins.Is("Disabled"), Outcome: plugins.Replace,
						Message: "cannot change from Enabled to Disabled in place, so the resource must be replaced"},
				},
			},
			CustomizeDiff: checkAccountSkuChange,
		},
	}
}

// accountIPRuleIsPublicIPv4 accepts a public IPv4 address or a public IPv4 CIDR
// block with a prefix of at most /30, as storage network rules require.
var accountIPRuleIsPublicIPv4 = plugins.CheckFunc(func(v any) error {
	s, ok := v.(string)
	if !ok {
		return fmt.Errorf("must be a string")
	}
	invalid := fmt.Errorf("must be an IPv4 address or an IPv4 CIDR block with a prefix of /30 or shorter, got %q", s)
	var addr netip.Addr
	if strings.Contains(s, "/") {
		prefix, err := netip.ParsePrefix(s)
		if err != nil || !prefix.Addr().Is4() || prefix.Bits() > 30 {
			return invalid
		}
		addr = prefix.Addr()
	} else {
		a, err := netip.ParseAddr(s)
		if err != nil || !a.Is4() {
			return invalid
		}
		addr = a
	}
	if addr.IsPrivate() {
		return fmt.Errorf("must be a public IP address, got %q", s)
	}
	return nil
})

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
