package plugins

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
)

// Check validates one known, non-null value. Values have encoding/json shapes:
// string, float64, bool, []any and map[string]any; composite values may contain
// Unknown. The returned error reads as a predicate on the value, e.g. "must be
// between 7 and 90, got 100".
type Check interface {
	Check(v any) error
}

// CheckFunc adapts a function to Check.
type CheckFunc func(v any) error

func (f CheckFunc) Check(v any) error { return f(v) }

// stringCheck accepts strings that also pass check.
func stringCheck(check func(s string) error) Check {
	return CheckFunc(func(v any) error {
		s, err := asString(v)
		if err != nil {
			return err
		}
		return check(s)
	})
}

// stringIs accepts strings for which ok holds. message states the rule, and
// the error appends the value, e.g. `must be a UUID, got "x"`.
func stringIs(ok func(s string) bool, message string) Check {
	return stringCheck(func(s string) error {
		if !ok(s) {
			return fmt.Errorf("%s, got %q", message, s)
		}
		return nil
	})
}

// StringLength accepts strings of min to max characters.
func StringLength(minLength, maxLength int) Check {
	return stringCheck(func(s string) error {
		if n := utf8.RuneCountInString(s); n < minLength || n > maxLength {
			return fmt.Errorf("must be between %d and %d characters long, got %d", minLength, maxLength, n)
		}
		return nil
	})
}

// StringMatch accepts strings matching pattern. message states the rule, e.g.
// "must start with a letter".
func StringMatch(pattern, message string) Check {
	return stringIs(regexp.MustCompile(pattern).MatchString, message)
}

// StringNotMatch accepts strings not matching pattern. message states the
// rule, e.g. "must not end with a period".
func StringNotMatch(pattern, message string) Check {
	re := regexp.MustCompile(pattern)
	return stringIs(func(s string) bool { return !re.MatchString(s) }, message)
}

// IntBetween accepts whole numbers from min to max.
func IntBetween(minValue, maxValue int64) Check {
	return wholeNumberCheck(func(f float64) error {
		if f < float64(minValue) || f > float64(maxValue) {
			return fmt.Errorf("must be between %d and %d, got %v", minValue, maxValue, f)
		}
		return nil
	})
}

// IntAtLeast accepts whole numbers of at least min.
func IntAtLeast(minValue int64) Check {
	return wholeNumberCheck(func(f float64) error {
		if f < float64(minValue) {
			return fmt.Errorf("must be at least %d, got %v", minValue, f)
		}
		return nil
	})
}

// IntAtMost accepts whole numbers of at most max.
func IntAtMost(maxValue int64) Check {
	return wholeNumberCheck(func(f float64) error {
		if f > float64(maxValue) {
			return fmt.Errorf("must be at most %d, got %v", maxValue, f)
		}
		return nil
	})
}

// wholeNumberCheck accepts whole numbers that also pass check.
func wholeNumberCheck(check func(f float64) error) Check {
	return CheckFunc(func(v any) error {
		f, ok := v.(float64)
		if !ok || f != math.Trunc(f) {
			return fmt.Errorf("must be a whole number, got %s", describe(v))
		}
		return check(f)
	})
}

// Forbid rejects values equal to one of values: strings ignoring case, Go
// integers as JSON numbers, bools exactly. reason explains why, e.g.
// "purge protection cannot be disabled once enabled".
func Forbid(reason string, values ...any) Check {
	forbidden := jsonValues(values)
	return CheckFunc(func(v any) error {
		if equalAny(v, forbidden) {
			return fmt.Errorf("cannot be %s: %s", describe(v), reason)
		}
		return nil
	})
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// UUID accepts textual UUIDs in any letter case.
var UUID = stringIs(uuidPattern.MatchString, "must be a UUID")

// IPOption narrows IPv4OrCIDR.
type IPOption func(*ipOptions)

type ipOptions struct {
	maxPrefix  int
	publicOnly bool
}

// MaxPrefix rejects CIDR blocks with a prefix longer than bits, e.g.
// MaxPrefix(30) rejects "10.0.0.0/31". Plain addresses are unaffected.
func MaxPrefix(bits int) IPOption {
	return func(o *ipOptions) { o.maxPrefix = bits }
}

// PublicOnly rejects private (RFC 1918) addresses and blocks. Other special
// ranges, e.g. loopback, are not rejected.
func PublicOnly() IPOption {
	return func(o *ipOptions) { o.publicOnly = true }
}

// IPv4OrCIDR accepts an IPv4 address or an IPv4 CIDR block; host bits may be
// set in the block, IPv6 is rejected.
func IPv4OrCIDR(opts ...IPOption) Check {
	o := ipOptions{maxPrefix: 32}
	for _, opt := range opts {
		opt(&o)
	}
	return stringCheck(func(s string) error {
		addr, bits, ok := parseIPv4OrCIDR(s)
		if !ok {
			return fmt.Errorf("must be an IPv4 address or IPv4 CIDR block, got %q", s)
		}
		if bits > o.maxPrefix {
			return fmt.Errorf("must have a prefix of /%d or shorter, got %q", o.maxPrefix, s)
		}
		if o.publicOnly && addr.IsPrivate() {
			return fmt.Errorf("must not be a private (RFC 1918) address, got %q", s)
		}
		return nil
	})
}

// parseIPv4OrCIDR parses an IPv4 address (bits -1) or IPv4 CIDR block.
func parseIPv4OrCIDR(s string) (addr netip.Addr, bits int, ok bool) {
	if strings.Contains(s, "/") {
		prefix, err := netip.ParsePrefix(s)
		return prefix.Addr(), prefix.Bits(), err == nil && prefix.Addr().Is4()
	}
	addr, err := netip.ParseAddr(s)
	return addr, -1, err == nil && addr.Is4()
}

// ResourceID accepts Azure resource IDs. When types are given, the ID's
// resource type must equal one of them ignoring case, e.g.
// "Microsoft.Network/virtualNetworks/subnets".
func ResourceID(types ...string) Check {
	return stringCheck(func(s string) error {
		id, err := arm.ParseResourceID(s)
		if err != nil {
			return fmt.Errorf("must be an Azure resource ID, got %q", s)
		}
		if len(types) > 0 && !equalFoldAny(id.ResourceType.String(), types...) {
			return fmt.Errorf("must be the ID of a %s resource, got %q", strings.Join(types, " or "), s)
		}
		return nil
	})
}

// URL accepts absolute URLs with a host. When schemes are given, the scheme
// must equal one of them ignoring case.
func URL(schemes ...string) Check {
	return stringCheck(func(s string) error {
		u, err := url.Parse(s)
		if err != nil || !u.IsAbs() || u.Host == "" {
			return fmt.Errorf("must be an absolute URL, got %q", s)
		}
		if len(schemes) > 0 && !equalFoldAny(u.Scheme, schemes...) {
			return fmt.Errorf("must be a %s URL, got %q", strings.Join(schemes, " or "), s)
		}
		return nil
	})
}

// RFC3339 accepts RFC 3339 timestamps, e.g. "2024-01-02T15:04:05Z".
var RFC3339 = stringIs(func(s string) bool {
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}, "must be an RFC 3339 timestamp")

// Base64 accepts standard, padded base64.
var Base64 = stringIs(func(s string) bool {
	_, err := base64.StdEncoding.DecodeString(s)
	return err == nil
}, "must be base64 encoded")

// JSONString accepts strings holding a JSON document.
var JSONString = stringIs(func(s string) bool { return json.Valid([]byte(s)) }, "must be a JSON document")

// OneOfIgnoreCase accepts strings equal, ignoring case, to one of values. The
// catalog test checks it accepts every value the bicep definition declares.
func OneOfIgnoreCase(values ...string) Check {
	return oneOfIgnoreCase(values)
}

type oneOfIgnoreCase []string

func (o oneOfIgnoreCase) Check(v any) error {
	s, err := asString(v)
	if err != nil {
		return err
	}
	if !o.acceptsLiteral(s) {
		return fmt.Errorf("must be one of [%s] (case-insensitive), got %q", strings.Join(o, ", "), s)
	}
	return nil
}

func (o oneOfIgnoreCase) acceptsLiteral(s string) bool {
	return equalFoldAny(s, o...)
}

// DelimitedOneOfIgnoreCase accepts strings of sep-separated tokens, each, after
// trimming spaces, equal ignoring case to one of values, e.g. "Read; Write".
// Empty tokens are rejected. The catalog test checks it accepts every value the
// bicep definition declares.
func DelimitedOneOfIgnoreCase(sep string, values ...string) Check {
	return delimitedOneOfIgnoreCase{sep: sep, values: values}
}

type delimitedOneOfIgnoreCase struct {
	sep    string
	values oneOfIgnoreCase
}

func (d delimitedOneOfIgnoreCase) Check(v any) error {
	s, err := asString(v)
	if err != nil {
		return err
	}
	if !d.acceptsLiteral(s) {
		return fmt.Errorf("must be a %q-separated list of [%s] (case-insensitive), got %q", d.sep, strings.Join(d.values, ", "), s)
	}
	return nil
}

func (d delimitedOneOfIgnoreCase) acceptsLiteral(s string) bool {
	for _, token := range strings.Split(s, d.sep) {
		if !d.values.acceptsLiteral(strings.TrimSpace(token)) {
			return false
		}
	}
	return true
}

// KnownValues accepts strings equal, ignoring case, to one of the values the
// API definition of the configured version declares at the path, or to one of
// extra. Most Azure enums are extensible, so schema validation accepts any
// string for them; KnownValues limits such a property to its known values.
// Use extra for values the API accepts although some versions' definitions
// omit them. KnownValues must be a direct check of a Validate path, not inside
// All or Any, and is skipped when the definition is not available.
func KnownValues(extra ...string) Check {
	return knownValues{extra: extra}
}

// DelimitedKnownValues is KnownValues for strings of sep-separated tokens,
// e.g. "Logging, Metrics": every token must be known.
func DelimitedKnownValues(sep string, extra ...string) Check {
	return knownValues{sep: sep, extra: extra}
}

type knownValues struct {
	sep   string
	extra []string
}

// Check accepts every value: Validate checks with bind instead, which knows
// the declared values.
func (k knownValues) Check(any) error { return nil }

// bind returns the check for the declared values plus the extra values the
// declaration lacks.
func (k knownValues) bind(declared []string) Check {
	values := oneOfIgnoreCase(slices.Clip(declared))
	for _, extra := range k.extra {
		if !values.acceptsLiteral(extra) {
			values = append(values, extra)
		}
	}
	if k.sep == "" {
		return values
	}
	return delimitedOneOfIgnoreCase{sep: k.sep, values: values}
}

// MinItems accepts lists of at least n items.
func MinItems(n int) Check {
	return listCheck(func(list []any) error {
		if len(list) < n {
			return fmt.Errorf("must have at least %d items, got %d", n, len(list))
		}
		return nil
	})
}

// MaxItems accepts lists of at most n items.
func MaxItems(n int) Check {
	return listCheck(func(list []any) error {
		if len(list) > n {
			return fmt.Errorf("must have at most %d items, got %d", n, len(list))
		}
		return nil
	})
}

// listCheck accepts lists that also pass check.
func listCheck(check func(list []any) error) Check {
	return CheckFunc(func(v any) error {
		list, err := asList(v)
		if err != nil {
			return err
		}
		return check(list)
	})
}

// All accepts values passing every check, returning the first error.
func All(checks ...Check) Check {
	return allChecks(checks)
}

type allChecks []Check

func (a allChecks) Check(v any) error {
	for _, check := range a {
		if err := check.Check(v); err != nil {
			return err
		}
	}
	return nil
}

// AsWarning reports the errors of check as warnings rather than errors, for a
// value the API accepts and stores although it is likely a mistake, e.g. a
// tenant ID that is not a UUID. It must be a direct check of a Validate path,
// not inside All or Any.
func AsWarning(check Check) Check {
	return warning{check: check}
}

type warning struct{ check Check }

// WarningCheck returns the check AsWarning wraps, and whether check is such
// a wrapper.
func WarningCheck(check Check) (Check, bool) {
	w, ok := check.(warning)
	return w.check, ok
}

func (w warning) Check(v any) error { return w.check.Check(v) }

// nestsDirectCheck reports whether c combines a KnownValues or AsWarning
// check, which only work as direct checks of a Validate path.
func nestsDirectCheck(c Check) bool {
	var children []Check
	switch c := c.(type) {
	case allChecks:
		children = c
	case warning:
		children = []Check{c.check}
	}
	for _, child := range children {
		switch child.(type) {
		case knownValues, warning:
			return true
		}
		if nestsDirectCheck(child) {
			return true
		}
	}
	return false
}

func asString(v any) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("must be a string, got %s", describe(v))
	}
	return s, nil
}

func asList(v any) ([]any, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("must be a list, got %s", describe(v))
	}
	return list, nil
}

// describeChecks summarizes checks for the docs. Checks built from functions
// have no description, so only their presence is reported.
func describeChecks(checks []Check) string {
	parts := make([]string, 0, len(checks))
	for _, c := range checks {
		parts = append(parts, describeCheck(c))
	}
	return strings.Join(slices.Compact(parts), "; ")
}

func describeCheck(c Check) string {
	switch c := c.(type) {
	case knownValues:
		if c.sep != "" {
			return fmt.Sprintf("warns on %q-separated values the API definition does not list", c.sep)
		}
		return "warns on values the API definition does not list"
	case oneOfIgnoreCase:
		return fmt.Sprintf("must be one of [%s]", strings.Join(c, ", "))
	case delimitedOneOfIgnoreCase:
		return fmt.Sprintf("must be a %q-separated list of [%s]", c.sep, strings.Join(c.values, ", "))
	case warning:
		return describeCheck(c.check) + ", as a warning"
	case allChecks:
		return describeChecks(c)
	}
	return "is validated"
}
