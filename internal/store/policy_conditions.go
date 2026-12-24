package store

import (
	"net"
	"strconv"
	"strings"
)

// PolicyAllowsWithContext evaluates policy JSON with request context for
// Condition blocks. Supported operators: IpAddress, NotIpAddress,
// StringEquals, StringNotEquals, StringEqualsIgnoreCase, StringLike,
// StringNotLike, Bool. An empty policy allows everything; Deny wins.
func PolicyAllowsWithContext(doc, action, resource string, ctx map[string]string) (bool, error) {
	if strings.TrimSpace(doc) == "" {
		return true, nil
	}
	p, err := ParsePolicy(doc)
	if err != nil {
		return false, err
	}
	allowed := false
	for _, st := range p.Statement {
		if !matchAny(st.Action, action) || !matchAny(st.Resource, resource) {
			continue
		}
		if !policyConditionsMatch(st.Condition, ctx) {
			continue
		}
		if st.Effect == "Deny" {
			return false, nil
		}
		allowed = true
	}
	return allowed, nil
}

func conditionValues(raw any) []string {
	switch v := raw.(type) {
	case string:
		return []string{v}
	case bool:
		return []string{strconv.FormatBool(v)}
	case float64:
		return []string{strconv.FormatFloat(v, 'f', -1, 64)}
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			out = append(out, conditionValues(item)...)
		}
		return out
	case []string:
		return v
	default:
		return nil
	}
}

func lookupContext(ctx map[string]string, key string) (string, bool) {
	if v, ok := ctx[key]; ok {
		return v, true
	}
	for k, v := range ctx {
		if strings.EqualFold(k, key) {
			return v, true
		}
	}
	return "", false
}

func ipMatches(values []string, ipStr string) bool {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}
	for _, v := range values {
		v = strings.TrimSpace(v)
		if strings.Contains(v, "/") {
			if _, cidr, err := net.ParseCIDR(v); err == nil && cidr.Contains(ip) {
				return true
			}
			continue
		}
		if other := net.ParseIP(v); other != nil && other.Equal(ip) {
			return true
		}
	}
	return false
}

// policyConditionsMatch checks every condition block; all operators and keys
// must match (AND), while values inside one key are OR-ed.
func policyConditionsMatch(cond map[string]map[string]any, ctx map[string]string) bool {
	for op, pairs := range cond {
		for key, raw := range pairs {
			values := conditionValues(raw)
			got, present := lookupContext(ctx, key)
			var ok bool
			switch {
			case strings.EqualFold(op, "IpAddress"):
				ok = present && ipMatches(values, got)
			case strings.EqualFold(op, "NotIpAddress"):
				ok = !present || !ipMatches(values, got)
			case strings.EqualFold(op, "StringEquals"):
				ok = present && matchAnyExact(values, got)
			case strings.EqualFold(op, "StringNotEquals"):
				ok = !present || !matchAnyExact(values, got)
			case strings.EqualFold(op, "StringEqualsIgnoreCase"):
				ok = present && matchAnyFold(values, got)
			case strings.EqualFold(op, "StringLike"):
				ok = present && matchAny(values, got)
			case strings.EqualFold(op, "StringNotLike"):
				ok = !present || !matchAny(values, got)
			case strings.EqualFold(op, "Bool"):
				ok = present && matchAnyFold(values, got)
			default:
				ok = false
			}
			if !ok {
				return false
			}
		}
	}
	return true
}

func matchAnyExact(values []string, got string) bool {
	for _, v := range values {
		if v == got {
			return true
		}
	}
	return false
}

func matchAnyFold(values []string, got string) bool {
	for _, v := range values {
		if strings.EqualFold(v, got) {
			return true
		}
	}
	return false
}
