package store

import "strings"

// ValidTenantName reports whether tenant is a safe tenant identifier:
// 1-64 characters of letters, digits, dot, underscore and hyphen.
func ValidTenantName(tenant string) bool {
	if tenant == "" || len(tenant) > 64 {
		return false
	}
	for _, r := range tenant {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return !strings.HasPrefix(tenant, ".") && !strings.Contains(tenant, "..")
}
