//go:build linux

package browser

import "path/filepath"

// NativeHostManifestPaths returns the Linux Chrome and Chromium Native Messaging host manifest paths.
func NativeHostManifestPaths(home string) []string {
	return []string{
		filepath.Join(home, ".config", "google-chrome", "NativeMessagingHosts", HostName+".json"),
		filepath.Join(home, ".config", "chromium", "NativeMessagingHosts", HostName+".json"),
	}
}
