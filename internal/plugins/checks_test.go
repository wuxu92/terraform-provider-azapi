package plugins_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

func TestChecks(t *testing.T) {
	const subnet = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Network/virtualNetworks/vnet/subnets/default"
	list := func(items ...any) []any { return items }
	policy := func(objectID, applicationID any) map[string]any {
		return map[string]any{"objectId": objectID, "app": map[string]any{"id": applicationID}}
	}
	failing := func(message string) plugins.Check {
		return plugins.CheckFunc(func(any) error { return errors.New(message) })
	}
	cases := []struct {
		name    string
		check   plugins.Check
		value   any
		ok      bool
		message string // substring of the error, when set
	}{
		{"ipv4", plugins.IPv4OrCIDR(), "10.1.2.3", true, ""},
		{"ipv4 cidr", plugins.IPv4OrCIDR(), "10.1.2.0/24", true, ""},
		{"ipv4 cidr with host bits", plugins.IPv4OrCIDR(), "10.1.2.3/24", true, ""},
		{"ipv6", plugins.IPv4OrCIDR(), "2001:db8::1", false, ""},
		{"ipv6 cidr", plugins.IPv4OrCIDR(), "2001:db8::/32", false, ""},
		{"bad prefix", plugins.IPv4OrCIDR(), "10.1.2.0/33", false, ""},
		{"max prefix boundary", plugins.IPv4OrCIDR(plugins.MaxPrefix(30)), "203.0.113.0/30", true, ""},
		{"max prefix exceeded", plugins.IPv4OrCIDR(plugins.MaxPrefix(30)), "203.0.113.0/31", false, "/30 or shorter"},
		{"max prefix plain address", plugins.IPv4OrCIDR(plugins.MaxPrefix(30)), "203.0.113.1", true, ""},
		{"public only private", plugins.IPv4OrCIDR(plugins.PublicOnly()), "10.0.0.1", false, "must not be a private (RFC 1918) address"},
		{"public only private cidr", plugins.IPv4OrCIDR(plugins.PublicOnly()), "192.168.0.0/16", false, ""},
		{"public only public", plugins.IPv4OrCIDR(plugins.PublicOnly()), "203.0.113.7", true, ""},
		{"int lower bound", plugins.IntBetween(7, 90), 7.0, true, ""},
		{"int upper bound", plugins.IntBetween(7, 90), 90.0, true, ""},
		{"int below", plugins.IntBetween(7, 90), 6.0, false, "must be between 7 and 90, got 6"},
		{"int fraction", plugins.IntBetween(7, 90), 30.5, false, "whole number"},
		{"int as string", plugins.IntBetween(7, 90), "30", false, ""},
		{"int at least boundary", plugins.IntAtLeast(1), 1.0, true, ""},
		{"int at least below", plugins.IntAtLeast(1), 0.0, false, "must be at least 1, got 0"},
		{"int at least fraction", plugins.IntAtLeast(1), 1.5, false, "whole number"},
		{"int at most boundary", plugins.IntAtMost(10), 10.0, true, ""},
		{"int at most above", plugins.IntAtMost(10), 11.0, false, "must be at most 10, got 11"},
		{"int one of", plugins.IntOneOf(1, 2, 4), 4.0, true, ""},
		{"int one of miss", plugins.IntOneOf(1, 2, 4), 3.0, false, ""},
		{"int one of fraction", plugins.IntOneOf(1, 2, 4), 1.5, false, ""},
		{"float fraction", plugins.FloatBetween(0, 1), 0.5, true, ""},
		{"float boundary", plugins.FloatBetween(0, 1), 1.0, true, ""},
		{"float above", plugins.FloatBetween(0, 1), 1.01, false, ""},
		{"float as string", plugins.FloatBetween(0, 1), "0.5", false, ""},
		{"forbid false", plugins.Forbid("purge protection is permanent", false), false, false, "cannot be false: purge protection is permanent"},
		{"forbid false allows true", plugins.Forbid("permanent", false), true, true, ""},
		{"forbid string case", plugins.Forbid("must stay on", "Disabled"), "disabled", false, `cannot be "disabled": must stay on`},
		{"forbid string other", plugins.Forbid("must stay on", "Disabled"), "Enabled", true, ""},
		{"forbid go int", plugins.Forbid("reserved", 7), 7.0, false, ""},
		{"forbid go int other", plugins.Forbid("reserved", 7), 7.5, true, ""},
		{"resource id", plugins.ResourceID(), subnet, true, ""},
		{"resource id invalid", plugins.ResourceID(), "not-an-id", false, ""},
		{"resource id type", plugins.ResourceID("Microsoft.Network/virtualNetworks/subnets"), subnet, true, ""},
		{"resource id type case", plugins.ResourceID("microsoft.network/VIRTUALNETWORKS/subnets"), subnet, true, ""},
		{"resource id wrong type", plugins.ResourceID("Microsoft.Network/virtualNetworks"), subnet, false, ""},
		{"url any scheme", plugins.URL(), "ftp://example.com/x", true, ""},
		{"url scheme case", plugins.URL("https"), "HTTPS://example.com", true, ""},
		{"url wrong scheme", plugins.URL("https"), "http://example.com", false, ""},
		{"url relative", plugins.URL(), "/path", false, ""},
		{"url no host", plugins.URL(), "mailto:a@example.com", false, ""},
		{"duration in bounds", plugins.ISO8601Duration("PT15M", "PT2H"), "PT1H", true, ""},
		{"duration lower bound", plugins.ISO8601Duration("PT15M", "PT2H"), "PT15M", true, ""},
		{"duration upper bound", plugins.ISO8601Duration("PT15M", "PT2H"), "PT1H60M", true, ""},
		{"duration below", plugins.ISO8601Duration("PT15M", "PT2H"), "PT10M", false, "must be between PT15M and PT2H"},
		{"duration above", plugins.ISO8601Duration("PT15M", "PT2H"), "P1D", false, ""},
		{"duration bare T", plugins.ISO8601Duration("", ""), "PT", false, "ISO 8601 duration"},
		{"duration bare P", plugins.ISO8601Duration("", ""), "P", false, ""},
		{"duration hours without T", plugins.ISO8601Duration("", ""), "P1H", false, ""},
		{"duration fractional seconds", plugins.ISO8601Duration("", "PT1M"), "PT0.5S", true, ""},
		{"duration full", plugins.ISO8601Duration("", ""), "P1Y2M3W4DT5H6M7S", true, ""},
		{"duration month vs minute", plugins.ISO8601Duration("P29D", ""), "P1M", true, ""},
		{"duration open min", plugins.ISO8601Duration("", "P1Y"), "P366D", false, "must be at most P1Y"},
		{"duration open max", plugins.ISO8601Duration("P1W", ""), "P6D", false, "must be at least P1W"},
		{"rfc3339", plugins.RFC3339, "2024-01-02T15:04:05Z", true, ""},
		{"rfc3339 offset", plugins.RFC3339, "2024-01-02T15:04:05.5+02:00", true, ""},
		{"rfc3339 date only", plugins.RFC3339, "2024-01-02", false, ""},
		{"base64", plugins.Base64, "aGVsbG8=", true, ""},
		{"base64 unpadded", plugins.Base64, "aGVsbG8", false, ""},
		{"json string", plugins.JSONString, `{"a":[1,2]}`, true, ""},
		{"json string invalid", plugins.JSONString, `{"a":`, false, ""},
		{"delimited", plugins.DelimitedOneOfIgnoreCase(";", "Read", "Write"), "read; WRITE", true, ""},
		{"delimited single", plugins.DelimitedOneOfIgnoreCase(";", "Read", "Write"), "Write", true, ""},
		{"delimited miss", plugins.DelimitedOneOfIgnoreCase(";", "Read", "Write"), "Read;Delete", false, ""},
		{"delimited empty token", plugins.DelimitedOneOfIgnoreCase(";", "Read", "Write"), "Read;;Write", false, ""},
		{"delimited empty", plugins.DelimitedOneOfIgnoreCase(";", "Read", "Write"), "", false, ""},
		{"min items boundary", plugins.MinItems(1), list("a"), true, ""},
		{"min items below", plugins.MinItems(1), list(), false, "at least 1 items, got 0"},
		{"max items boundary", plugins.MaxItems(2), list("a", "b"), true, ""},
		{"max items above", plugins.MaxItems(2), list("a", "b", "c"), false, ""},
		{"max items not list", plugins.MaxItems(2), "a", false, "must be a list"},
		{"max entries boundary", plugins.MaxEntries(1), map[string]any{"a": "1"}, true, ""},
		{"max entries above", plugins.MaxEntries(1), map[string]any{"a": "1", "b": "2"}, false, ""},
		{"max entries not object", plugins.MaxEntries(1), list(), false, ""},
		{"unique", plugins.UniqueBy("objectId"), list(policy("A", nil), policy("B", nil)), true, ""},
		{"unique case-insensitive dup", plugins.UniqueBy("objectId"), list(policy("A", nil), policy("B", nil), policy("a", nil)), false, "must have unique objectId: items 0 and 2 are equal"},
		{"unique compound distinct", plugins.UniqueBy("objectId", "app.id"), list(policy("A", "x"), policy("A", "y"), policy("A", nil)), true, ""},
		{"unique compound dup", plugins.UniqueBy("objectId", "app.id"), list(policy("A", "x"), policy("B", "x"), policy("a", "X")), false, "must have unique objectId, app.id: items 0 and 2 are equal"},
		{"unique absent equals null", plugins.UniqueBy("objectId", "app.id"), list(map[string]any{"objectId": "A"}, policy("A", nil)), false, ""},
		{"unique number vs string", plugins.UniqueBy("objectId"), list(policy(1.0, nil), policy("1", nil)), true, ""},
		{"unique unknown skipped", plugins.UniqueBy("objectId"), list(policy(plugins.Unknown, nil), policy(plugins.Unknown, nil)), true, ""},
		{"unique unknown parent skipped", plugins.UniqueBy("app.id"), list(map[string]any{"app": plugins.Unknown}, map[string]any{"app": plugins.Unknown}), true, ""},
		{"unique non-objects skipped", plugins.UniqueBy("objectId"), list("a", "a"), true, ""},
		{"all", plugins.All(plugins.StringLength(1, 5), plugins.StringMatch(`^a`, "must start with a")), "abc", true, ""},
		{"all first error", plugins.All(failing("first"), failing("second")), "x", false, "first"},
		{"any", plugins.Any(plugins.UUID, plugins.StringMatch(`^a`, "must start with a")), "abc", true, ""},
		{"any last error", plugins.Any(failing("first"), failing("second")), "x", false, "second"},
		{"string not match", plugins.StringNotMatch(`\.$`, "must not end with a period"), "name", true, ""},
		{"string not match rejects", plugins.StringNotMatch(`\.$`, "must not end with a period"), "name.", false, "must not end with a period"},
		{"uuid upper", plugins.UUID, "6F1D0B8C-1A2B-4C3D-8E9F-001122334455", true, ""},
		{"uuid short", plugins.UUID, "6f1d0b8c-1a2b-4c3d-8e9f-00112233445", false, ""},
		{"one of case", plugins.OneOfIgnoreCase("GetRotationPolicy"), "getrotationpolicy", true, ""},
		{"one of miss", plugins.OneOfIgnoreCase("Get"), "Got", false, ""},
		{"length counts runes", plugins.StringLength(1, 2), "éé", true, ""},
	}
	for _, c := range cases {
		err := c.check.Check(c.value)
		if (err == nil) != c.ok {
			t.Errorf("%s: Check(%v) error = %v, want ok=%v", c.name, c.value, err, c.ok)
			continue
		}
		if err != nil && !strings.Contains(err.Error(), c.message) {
			t.Errorf("%s: Check(%v) error = %q, want it to contain %q", c.name, c.value, err, c.message)
		}
	}
}
