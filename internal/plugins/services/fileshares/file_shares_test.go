package fileshares_test

import (
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins/acceptance"
)

type M = acceptance.M

// share returns the properties of an NFS share on SSD with the smallest
// provisioning, with set merged over them; a nil value removes a property.
func share(set M) M {
	properties := M{
		"mediaTier":                      "SSD",
		"redundancy":                     "Local",
		"protocol":                       "NFS",
		"provisionedStorageGiB":          32,
		"provisionedIOPerSec":            3000,
		"provisionedThroughputMiBPerSec": 100,
	}
	for k, v := range set {
		if v == nil {
			delete(properties, k)
			continue
		}
		properties[k] = v
	}
	return M{"properties": properties}
}

// tagged sets the body's tags to {"step": step}.
func tagged(body M, step string) M {
	body["tags"] = M{"step": step}
	return body
}

func TestAccFileShares(t *testing.T) {
	acceptance.Run(t, fileSharesSuite())
}

func fileSharesSuite() acceptance.Suite {
	cases := []acceptance.Case{
		// Validate.
		{
			Name: "storageTooSmall", Rules: []string{"validate:properties.provisionedStorageGiB"},
			Script: acceptance.FlagsOnCreate(share(M{"provisionedStorageGiB": 31}), "32",
				acceptance.AzureRejects(`Resource property 'ProvisionedStorageGiB' has invalid value`)),
		},
		{
			Name: "allowedSubnetNotResourceID", Rules: []string{"validate:properties.publicAccessProperties.allowedSubnets[]"},
			Script: acceptance.FlagsOnCreate(share(M{"publicAccessProperties": M{"allowedSubnets": []any{"not-a-subnet-id"}}}),
				"must be an Azure resource ID",
				acceptance.AzureRejects(`AllowedVirtualNetworks entry 'not-a-subnet-id' is not a valid ARM resource ID`)),
		},

		// Removals Azure refuses. azapi plans no update for a body that only
		// removes what Azure returns, so each change also flips a property
		// Azure updates in place.
		{
			Name: "protocolRemoved", Rules: []string{"transition:properties.protocol"},
			Script: acceptance.RejectsChange(share(M{"publicNetworkAccess": "Enabled"}),
				share(M{"publicNetworkAccess": "Disabled", "protocol": nil}), "cannot be removed",
				acceptance.AzureRejects(`Resource property 'Protocols' has invalid value`)),
		},
		{
			Name: "storageRemoved", Rules: []string{"transition:properties.provisionedStorageGiB"},
			Script: acceptance.RejectsChange(share(M{"publicNetworkAccess": "Enabled"}),
				share(M{"publicNetworkAccess": "Disabled", "provisionedStorageGiB": nil}), "cannot be removed",
				acceptance.AzureRejects(`Resource property 'ProvisionedStorageGiB' has invalid value`)),
		},
		{
			// Removing properties removes the protocol and the storage too,
			// so no body breaks the properties rule alone. Only tags are
			// left to change.
			Name: "propertiesRemoved",
			Rules: []string{"transition:properties", "transition:properties.protocol",
				"transition:properties.provisionedStorageGiB"},
			Script: acceptance.RejectsChange(tagged(share(nil), "from"), tagged(M{}, "to"), "cannot be removed",
				acceptance.AzureRejects(`Request body cannot be deserialized`)),
		},

		// Decreases Azure takes but does not apply: within 24 hours of an
		// increase, the update succeeds and the share keeps the higher value.
		{
			Name: "iopsDecreaseIgnored", Rules: []string{"transition:properties.provisionedIOPerSec"},
			Script: acceptance.WarnsOnChange(share(nil), share(M{"provisionedIOPerSec": 3000}), "not applied in place",
				acceptance.AzureIgnores(acceptance.Remote("properties.provisionedIOPerSec", 6000))).
				Through(share(M{"provisionedIOPerSec": 6000}), acceptance.Remote("properties.provisionedIOPerSec", 6000)),
		},
		{
			Name: "throughputDecreaseIgnored", Rules: []string{"transition:properties.provisionedThroughputMiBPerSec"},
			Script: acceptance.WarnsOnChange(share(nil), share(M{"provisionedThroughputMiBPerSec": 100}), "not applied in place",
				acceptance.AzureIgnores(acceptance.Remote("properties.provisionedThroughputMiBPerSec", 200))).
				Through(share(M{"provisionedThroughputMiBPerSec": 200}), acceptance.Remote("properties.provisionedThroughputMiBPerSec", 200)),
		},
	}
	return acceptance.Suite{
		Type:    "Microsoft.FileShares/fileShares",
		Fixture: acceptance.Fixture{Location: true},
		Gating:  share(M{"provisionedStorageGiB": 31}),
		Cases:   cases,
	}
}
