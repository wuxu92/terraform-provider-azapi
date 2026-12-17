package fileshares

import (
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// FileShares returns the plugin for Microsoft.FileShares/fileShares. Its rules
// were confirmed live at API version 2026-06-01 (NFS shares on SSD); the plugin
// is advisory.
func FileShares() plugins.Plugin {
	return plugins.Plugin{
		Type:     "Microsoft.FileShares/fileShares",
		Versions: plugins.From("2026-06-01"),
		Rules: plugins.Rules{
			Validate: map[string][]plugins.Check{
				"properties.provisionedStorageGiB": {
					plugins.IntAtLeast(32), // armprobe domain:properties.provisionedStorageGiB@ae8f0caf#23b4c268
				},
				"properties.publicAccessProperties.allowedSubnets[]": {
					plugins.ResourceID("Microsoft.Network/virtualNetworks/subnets"), // armprobe domain:properties.publicAccessProperties.allowedSubnets[]@117ee6c4#7e741f29
				},
			},
			// Azure's values when the property is omitted.
			Defaults: map[string]any{
				"properties.mediaTier": "SSD", // armprobe default:properties.mediaTier@2a2dd7e3#ebf0ac31
				"properties.nfsProtocolProperties.encryptionInTransitRequired": "Enabled",      // armprobe default:properties.nfsProtocolProperties.encryptionInTransitRequired@730faa8c#66604e4a
				"properties.nfsProtocolProperties.rootSquash":                  "NoRootSquash", // armprobe default:properties.nfsProtocolProperties.rootSquash@3c972bad#45767573
				"properties.publicAccessProperties.allowedSubnets":             []any{},        // armprobe default:properties.publicAccessProperties.allowedSubnets@c5a6ec40#54640c2b
				"properties.publicNetworkAccess":                               "Enabled",      // armprobe default:properties.publicNetworkAccess@600e5e27#c783f8d1
				"properties.redundancy":                                        "Local",        // armprobe default:properties.redundancy@0f73905c#cc90fbff
			},
			Requirements: []plugins.Requirement{
				{ID: "requirement:properties.provisionedStorageGiB:iops-max-depends-on-storage", Path: "properties.provisionedStorageGiB", When: plugins.Compare("properties.provisionedIOPerSec", plugins.AtLeast, 102400), Then: plugins.Compare("properties.provisionedStorageGiB", plugins.GreaterThan, 32), Message: "must be greater than 32 when `properties.provisionedIOPerSec` is at least 102400", On: plugins.Update},                           // armprobe constraint:properties.provisionedIOPerSec+properties.provisionedStorageGiB@e553b193#efaff599
				{ID: "requirement:properties.provisionedStorageGiB:throughput-max-depends-on-storage", Path: "properties.provisionedStorageGiB", When: plugins.Compare("properties.provisionedThroughputMiBPerSec", plugins.AtLeast, 10340), Then: plugins.Compare("properties.provisionedStorageGiB", plugins.GreaterThan, 32), Message: "must be greater than 32 when `properties.provisionedThroughputMiBPerSec` is at least 10340", On: plugins.Update}, // armprobe constraint:properties.provisionedStorageGiB+properties.provisionedThroughputMiBPerSec@8b8e7c3d#0acdc264
			},
			Transitions: map[string][]plugins.Transition{
				"properties": {
					{From: plugins.IsSet, To: plugins.Removed, Outcome: plugins.Reject, Message: "cannot be removed once set"}, // armprobe omission:properties@91932abf#c0d09a1b
				},
				"properties.protocol": {
					{From: plugins.IsSet, To: plugins.Removed, Outcome: plugins.Reject, Message: "cannot be removed once set"}, // armprobe omission:properties.protocol@9b4b8ed1#b0a7df09
				},
				"properties.provisionedIOPerSec": {
					{From: plugins.Is(6000), To: plugins.Is(3000), Outcome: plugins.Warn, Message: "is accepted but not applied in place"}, // armprobe mutability:properties.provisionedIOPerSec@6186bfdd#2d134711
				},
				"properties.provisionedStorageGiB": {
					{From: plugins.Is(64), To: plugins.Is(32), Outcome: plugins.Warn, Message: "is accepted but not applied in place"}, // armprobe mutability:properties.provisionedStorageGiB@9fcaff29#e952cc70
					{From: plugins.IsSet, To: plugins.Removed, Outcome: plugins.Reject, Message: "cannot be removed once set"},         // armprobe omission:properties.provisionedStorageGiB@25ac1f34#45776c64
				},
				"properties.provisionedThroughputMiBPerSec": {
					{From: plugins.Is(200), To: plugins.Is(100), Outcome: plugins.Warn, Message: "is accepted but not applied in place"}, // armprobe mutability:properties.provisionedThroughputMiBPerSec@87243c51#955d8a56
				},
			},
		},
	}
}
