package fileshares

import (
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// FileShares returns the plugin for Microsoft.FileShares/fileShares. Its rules
// were confirmed live at API version 2026-06-01 with NFS shares on SSD.
func FileShares() plugins.Plugin {
	return plugins.Plugin{
		Type:            "Microsoft.FileShares/fileShares",
		Versions:        plugins.From("2026-06-01"),
		Enforce:         true,
		VerifiedThrough: "2026-06-01",
		Rules: plugins.Rules{
			Validate: map[string][]plugins.Check{
				"properties.provisionedStorageGiB": {
					plugins.IntAtLeast(32), // armprobe domain:properties.provisionedStorageGiB@ae8f0caf#23b4c268
				},
				"properties.publicAccessProperties.allowedSubnets[]": {
					plugins.ResourceID("Microsoft.Network/virtualNetworks/subnets"), // armprobe domain:properties.publicAccessProperties.allowedSubnets[]@117ee6c4#7e741f29
				},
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
					{From: plugins.IsSet, To: plugins.Removed, Outcome: plugins.Reject, Message: "cannot be removed once set"}, // armprobe omission:properties.provisionedStorageGiB@25ac1f34#45776c64
				},
				"properties.provisionedThroughputMiBPerSec": {
					{From: plugins.Is(200), To: plugins.Is(100), Outcome: plugins.Warn, Message: "is accepted but not applied in place"}, // armprobe mutability:properties.provisionedThroughputMiBPerSec@87243c51#955d8a56
				},
			},
		},
	}
}
