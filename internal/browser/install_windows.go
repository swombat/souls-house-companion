//go:build windows

package browser

// NativeHostManifestPaths returns nil on Windows (Mac + Linux scope for v1).
func NativeHostManifestPaths(_ string) []string {
	return nil
}
