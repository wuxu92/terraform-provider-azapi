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
		parts := strings.Split(s, sep)
		for i, t := range parts {
			parts[i] = strings.TrimSpace(t)
		}
		return foldedSet(parts)
	}
	return stringEquivalence(func(c, r string) bool { return reflect.DeepEqual(tokens(c), tokens(r)) })
}

// SetIgnoreCase holds for lists of strings with the same elements in any order
// and case, e.g. ["Get", "List"] and ["list", "get"]. A list's elements share
// its path, so it also holds for two strings that differ only in case.
var SetIgnoreCase Equivalence = func(config, remote any) bool {
	if IgnoreCase(config, remote) {
		return true
	}
	c, okC := stringList(config)
	r, okR := stringList(remote)
	return okC && okR && reflect.DeepEqual(foldedSet(c), foldedSet(r))
}

// stringList returns the elements of a list of strings.
func stringList(v any) ([]string, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(list))
	for i, item := range list {
		if out[i], ok = item.(string); !ok {
			return nil, false
		}
	}
	return out, true
}

// foldedSet returns the lower-cased items as a set.
func foldedSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[strings.ToLower(item)] = true
	}
	return out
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
