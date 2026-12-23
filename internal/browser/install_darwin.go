//go:build darwin

package browser

import "path/filepath"

// NativeHostManifestPaths returns the macOS Chrome Native Messaging host manifest paths.
func NativeHostManifestPaths(home string) []string {
	return []string{
		filepath.Join(home, "Library", "Application Support", "Google", "Chrome", "NativeMessagingHosts", HostName+".json"),
	}
}
