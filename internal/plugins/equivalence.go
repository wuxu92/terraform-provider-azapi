package plugins

import (
	"encoding/json"
	"reflect"
	"strings"
	"time"

	"github.com/Azure/terraform-provider-azapi/internal/azure/location"
)

// Equivalence reports whether a configured value and the value Azure returns
// for it are the same value written differently. When it holds, azapi_resource
// keeps the configured value in state, so the difference never shows in a plan.
type Equivalence func(config, remote any) bool

// stringEquivalence adapts fn to two string values; other shapes are never
// equivalent.
func stringEquivalence(fn func(config, remote string) bool) Equivalence {
	return func(config, remote any) bool {
		c, okC := config.(string)
		r, okR := remote.(string)
		return okC && okR && fn(c, r)
	}
}

// IgnoreCase holds for strings that differ only in case, such as resource IDs
// and enum values Azure re-cases.
var IgnoreCase = stringEquivalence(strings.EqualFold)

// CSVSetIgnoreCase holds for sep-delimited lists with the same tokens in any
// order and case, e.g. "Logging, Metrics" and "metrics,logging" with sep ",".
func CSVSetIgnoreCase(sep string) Equivalence {
	tokens := func(s string) map[string]bool {
		out := map[string]bool{}
		for _, t := range strings.Split(s, sep) {
			out[strings.ToLower(strings.TrimSpace(t))] = true
		}
		return out
	}
	return stringEquivalence(func(c, r string) bool { return reflect.DeepEqual(tokens(c), tokens(r)) })
}

// IPv4HostAsCIDR32 holds for an IPv4 address and the same address as a /32
// block, e.g. "203.0.113.4" and "203.0.113.4/32".
var IPv4HostAsCIDR32 = stringEquivalence(func(c, r string) bool {
	return strings.TrimSuffix(c, "/32") == strings.TrimSuffix(r, "/32")
})

// Location holds for Azure location names that normalize to the same name, e.g.
// "West US 2" and "westus2".
var Location = stringEquivalence(func(c, r string) bool { return location.Normalize(c) == location.Normalize(r) })

// JSONText holds for strings holding equal JSON documents.
var JSONText = stringEquivalence(func(c, r string) bool {
	var cv, rv any
	return json.Unmarshal([]byte(c), &cv) == nil && json.Unmarshal([]byte(r), &rv) == nil && reflect.DeepEqual(cv, rv)
})

// RFC3339Equal holds for RFC 3339 timestamps of the same instant.
var RFC3339Equal = stringEquivalence(func(c, r string) bool {
	ct, errC := time.Parse(time.RFC3339, c)
	rt, errR := time.Parse(time.RFC3339, r)
	return errC == nil && errR == nil && ct.Equal(rt)
})
