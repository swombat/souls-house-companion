package browser

import (
	"embed"
	"encoding/json"
	"io/fs"
)

//go:embed all:extension
var embeddedExtension embed.FS

// EmbeddedExtensionFS returns the embedded Manifest V3 extension tree rooted
// at the extension directory (manifest.json at the root).
func EmbeddedExtensionFS() fs.FS {
	sub, err := fs.Sub(embeddedExtension, "extension")
	if err != nil {
		panic(err)
	}
	return sub
}

// ExpectedExtensionVersion returns the version string from the embedded
// extension/manifest.json.
func ExpectedExtensionVersion() string {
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
