package acceptance

import (
	"reflect"
	"slices"
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// eachAt calls fn with the object and key of each value at the rule path
// raw in doc, absent or not, every element of an array marked [] in turn. A
// path that ends in [] stands for the array.
func eachAt(doc any, raw string, fn func(obj map[string]any, key string)) {
	var walk func(v any, segs []string)
	walk = func(v any, segs []string) {
		obj, ok := v.(map[string]any)
		if !ok {
			return
		}
		key, each := strings.CutSuffix(segs[0], "[]")
		if len(segs) == 1 {
			fn(obj, key)
			return
		}
		if !each {
			walk(obj[key], segs[1:])
			return
		}
		list, _ := obj[key].([]any)
		for _, e := range list {
			walk(e, segs[1:])
		}
	}
	walk(doc, strings.Split(raw, "."))
}

// valuesAt returns the values present at the rule path raw in doc, null
// included.
func valuesAt(doc any, raw string) []any {
	var out []any
	eachAt(doc, raw, func(obj map[string]any, key string) {
		if v, ok := obj[key]; ok {
			out = append(out, v)
		}
	})
	return out
}

// explicitNullAt reports whether doc has an explicit null at the rule path
// raw.
func explicitNullAt(doc any, raw string) bool {
	return slices.Contains(valuesAt(doc, raw), nil)
}

// sameBesides reports whether a and b are the same documents but for the
// values at the rule path raw.
func sameBesides(a, b map[string]any, raw string) bool {
	a, b = plugins.Copy(a).(map[string]any), plugins.Copy(b).(map[string]any)
	for _, doc := range []map[string]any{a, b} {
		eachAt(doc, raw, func(obj map[string]any, key string) { delete(obj, key) })
	}
	return reflect.DeepEqual(normalize(a), normalize(b))
}

// doc is the ARM document azapi_resource hands the plugin for body.
func (s Suite) doc(c Case, body M) map[string]any {
	d := offlineData()
	out, _ := document(s.Fixture.body(d, body)).(M)
	out["name"] = s.resourceName(d, c)
	if s.Fixture.Location && out["location"] == nil {
		out["location"] = d.LocationPrimary
	}
	return out
}

// requestBody is the body azapi_resource compares with the remote body.
func (s Suite) requestBody(body M) map[string]any {
	out, _ := document(s.Fixture.body(offlineData(), body)).(M)
	return out
}
