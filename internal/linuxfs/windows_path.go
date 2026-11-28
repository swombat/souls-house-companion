package linuxfs

import (
	"strings"

	"github.com/swombat/souls-house-companion/internal/volumes"
)

const maxWindowsRelPathBytes = 4095

// validateWindowsRelPath enforces strict protocol-relative path rules for
// Windows: forward-slash separated, no backslashes, no colons (ADS or drive
// prefixes), no traversal segments, no trailing dots/spaces, no wildcards, and
// no reserved DOS device names.
func validateWindowsRelPath(path string) bool {
	if path == "" || len(path) > maxWindowsRelPathBytes {
		return false
	}
	for i := 0; i < len(path); i++ {
		if path[i] < 0x20 || path[i] == '\\' || path[i] == ':' {
			return false
		}
	}
	if path == "." {
		return true
	}
	for _, part := range strings.Split(path, "/") {
		if err := volumes.ValidateWindowsComponent(part); err != nil {
			return false
		}
	}
	return true
}

// windowsPathDenied performs case-insensitive protected subtree matching.
func windowsPathDenied(protected []string, path string) bool {
	lp := strings.ToLower(path)
	for _, p := range protected {
		lprot := strings.ToLower(p)
		if lprot == "." || lp == lprot || strings.HasPrefix(lp, lprot+"/") {
			return true
		}
	}
	return false
}

// canonicalWindowsPrefixMatch verifies that childFinal is equal to rootFinal
// or strictly beneath rootFinal (case-insensitively).
func canonicalWindowsPrefixMatch(rootFinal, childFinal string) bool {
	r := strings.ToLower(rootFinal)
	c := strings.ToLower(childFinal)
	if r == "" || c == "" {
		return false
	}
	if c == r {
		return true
	}
	if strings.HasSuffix(r, `\`) {
		return strings.HasPrefix(c, r)
	}
	return strings.HasPrefix(c, r+`\`)
}
