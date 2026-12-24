package browser

import (
	"embed"
	"encoding/json"
	"io/fs"
	"strconv"
	"strings"
	"sync"
)

//go:embed all:extension
var embeddedExtension embed.FS

var (
	companionVersionMu sync.RWMutex
	companionVersion   string
)

// SetCompanionVersion records the companion build version (for example "v0.7.1"
// from -X main.version) so the unpacked Chrome extension manifest and the
// bridge's expected_extension_version stay in lockstep with releases.
func SetCompanionVersion(raw string) {
	companionVersionMu.Lock()
	companionVersion = strings.TrimSpace(raw)
	companionVersionMu.Unlock()
}

// NormalizeExtensionVersion converts a companion build version such as "v0.7.1"
// or "v0.7.1-rc.1" into a Chrome Manifest V3 numeric version string (1 to 4
// dot-separated integers in 0..65535, not all zero, no leading zeros). Returns
// ("", false) for non-numeric development identifiers such as "development" or
// "dev-0365849".
func NormalizeExtensionVersion(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	if idx := strings.IndexAny(s, "-+"); idx >= 0 {
		s = s[:idx]
	}
	if s == "" {
		return "", false
	}
	parts := strings.Split(s, ".")
	if len(parts) < 1 || len(parts) > 4 {
		return "", false
	}
	allZero := true
	for _, p := range parts {
		if p == "" || (len(p) > 1 && p[0] == '0') {
			return "", false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return "", false
			}
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 65535 {
			return "", false
		}
		if n > 0 {
			allZero = false
		}
	}
	if allZero {
		return "", false
	}
	return strings.Join(parts, "."), true
}

// EmbeddedExtensionFS returns the embedded Manifest V3 extension tree rooted
// at the extension directory (manifest.json at the root).
func EmbeddedExtensionFS() fs.FS {
	sub, err := fs.Sub(embeddedExtension, "extension")
	if err != nil {
		panic(err)
	}
	return sub
}

func embeddedManifestVersion() string {
	data, err := fs.ReadFile(EmbeddedExtensionFS(), "manifest.json")
	if err != nil {
		return ""
	}
	var m struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(data, &m) != nil {
		return ""
	}
	return m.Version
}

// ExpectedExtensionVersion returns the Chrome extension version expected by
// this companion build: the normalized companion release version when set, or
// the version in the embedded extension/manifest.json for development builds.
func ExpectedExtensionVersion() string {
	companionVersionMu.RLock()
	raw := companionVersion
	companionVersionMu.RUnlock()
	if v, ok := NormalizeExtensionVersion(raw); ok {
		return v
	}
	return embeddedManifestVersion()
}

// extensionManifestBytes returns the embedded manifest.json with its "version"
// stamped to ExpectedExtensionVersion() when the companion build carries a
// release version.
func extensionManifestBytes() ([]byte, error) {
	data, err := fs.ReadFile(EmbeddedExtensionFS(), "manifest.json")
	if err != nil {
		return nil, err
	}
	want := ExpectedExtensionVersion()
	if want == "" || want == embeddedManifestVersion() {
		return data, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	doc["version"] = want
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}
