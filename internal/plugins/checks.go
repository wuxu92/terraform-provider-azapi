package plugins

import (
	"fmt"
	"math"
	"net/netip"
	"regexp"
	"strings"
	"unicode/utf8"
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

// StringLength accepts strings of min to max characters.
func StringLength(minLength, maxLength int) Check {
	return CheckFunc(func(v any) error {
		s, err := asString(v)
		if err != nil {
			return err
		}
		if n := utf8.RuneCountInString(s); n < minLength || n > maxLength {
			return fmt.Errorf("must be between %d and %d characters long, got %d", minLength, maxLength, n)
		}
		return nil
	})
}

// StringMatch accepts strings matching pattern. message states the rule, e.g.
// "must start with a letter".
func StringMatch(pattern, message string) Check {
	re := regexp.MustCompile(pattern)
	return CheckFunc(func(v any) error {
		s, err := asString(v)
		if err != nil {
			return err
		}
		if !re.MatchString(s) {
			return fmt.Errorf("%s, got %q", message, s)
		}
		return nil
	})
}

// IntBetween accepts whole numbers from min to max.
func IntBetween(minValue, maxValue int64) Check {
	return CheckFunc(func(v any) error {
		f, ok := v.(float64)
		if !ok || f != math.Trunc(f) {
			return fmt.Errorf("must be a whole number, got %s", describe(v))
		}
		if f < float64(minValue) || f > float64(maxValue) {
			return fmt.Errorf("must be between %d and %d, got %v", minValue, maxValue, f)
		}
		return nil
	})
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// UUID accepts textual UUIDs in any letter case.
var UUID Check = CheckFunc(func(v any) error {
	s, err := asString(v)
	if err != nil {
		return err
	}
	if !uuidPattern.MatchString(s) {
		return fmt.Errorf("must be a UUID, got %q", s)
	}
	return nil
})

// IPv4OrCIDR accepts an IPv4 address or an IPv4 CIDR block.
var IPv4OrCIDR Check = CheckFunc(func(v any) error {
	s, err := asString(v)
	if err != nil {
		return err
	}
	if strings.Contains(s, "/") {
		if prefix, err := netip.ParsePrefix(s); err == nil && prefix.Addr().Is4() {
			return nil
		}
	} else if addr, err := netip.ParseAddr(s); err == nil && addr.Is4() {
		return nil
	}
	return fmt.Errorf("must be an IPv4 address or IPv4 CIDR block, got %q", s)
})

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
	if !o.accepts(s) {
		return fmt.Errorf("must be one of [%s] (case-insensitive), got %q", strings.Join(o, ", "), s)
	}
	return nil
}

func (o oneOfIgnoreCase) accepts(s string) bool {
	for _, value := range o {
		if strings.EqualFold(value, s) {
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

func describe(v any) string {
	switch v := v.(type) {
	case string:
		return fmt.Sprintf("%q", v)
	case float64, bool:
		return fmt.Sprintf("%v", v)
	case []any:
		return "a list"
	case map[string]any:
		return "an object"
	default:
		return fmt.Sprintf("%T", v)
	}
}
