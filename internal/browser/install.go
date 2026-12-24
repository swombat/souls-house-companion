package browser

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// NativeHostManifest is the JSON schema Chrome reads from NativeMessagingHosts.
type NativeHostManifest struct {
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	Path           string   `json:"path"`
	Type           string   `json:"type"`
	AllowedOrigins []string `json:"allowed_origins"`
}

// UnpackExtension writes the embedded Chrome extension files into
// <stateDir>/chrome-extension, replacing stale files cleanly.
func UnpackExtension(stateDir string) (string, error) {
	if err := ensurePrivateDir(stateDir); err != nil {
		return "", err
	}
	dest := filepath.Join(stateDir, ExtensionDir)
	if info, err := os.Lstat(dest); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", errors.New("chrome-extension path is not a regular directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	// Stage into a sibling temp directory in stateDir, then swap so Chrome
	// never observes a half-unpacked extension directory.
	stage, err := os.MkdirTemp(stateDir, ".chrome-extension-stage-*")
	if err != nil {
		return "", err
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stage)
		}
	}()
	if err := os.Chmod(stage, 0700); err != nil {
		return "", err
	}

	extFS := EmbeddedExtensionFS()
	err = fs.WalkDir(extFS, ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(stage, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		var data []byte
		if rel == "manifest.json" {
			data, err = extensionManifestBytes()
		} else {
			data, err = fs.ReadFile(extFS, rel)
		}
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0600)
	})
	if err != nil {
		return "", err
	}

	backup := filepath.Join(stateDir, ".chrome-extension-prev")
	_ = os.RemoveAll(backup)
	hadOld := false
	if _, err := os.Stat(dest); err == nil {
		if err := os.Rename(dest, backup); err != nil {
			return "", err
		}
		hadOld = true
	}
	if err := os.Rename(stage, dest); err != nil {
		if hadOld {
			_ = os.Rename(backup, dest)
		}
		return "", err
	}
	cleanupStage = false
	if hadOld {
		_ = os.RemoveAll(backup)
	}
	return dest, nil
}

// SyncUnpackedExtension refreshes <stateDir>/chrome-extension when it already
// exists on disk and its manifest version differs from ExpectedExtensionVersion().
func SyncUnpackedExtension(stateDir string) error {
	manifestPath := filepath.Join(stateDir, ExtensionDir, "manifest.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var m struct {
		Version string            `json:"version"`
		Icons   map[string]string `json:"icons"`
	}
	if err := json.Unmarshal(raw, &m); err == nil && m.Version == ExpectedExtensionVersion() && len(m.Icons) > 0 {
		return nil
	}
	_, err = UnpackExtension(stateDir)
	return err
}

// InstallNativeHost unpacks the embedded extension into <stateDir>/chrome-extension
// and writes Chrome Native Messaging host manifests for the current platform.
func InstallNativeHost(home, stateDir, binaryPath string) (string, []string, error) {
	if home == "" || stateDir == "" || binaryPath == "" {
		return "", nil, errors.New("home, stateDir and binaryPath are required")
	}
	if !filepath.IsAbs(binaryPath) {
		abs, err := filepath.Abs(binaryPath)
		if err != nil {
			return "", nil, err
		}
		binaryPath = abs
	}
	extDir, err := UnpackExtension(stateDir)
	if err != nil {
		return "", nil, err
	}
	paths := NativeHostManifestPaths(home)
	if len(paths) == 0 {
		return extDir, nil, nil
	}
	manifest := NativeHostManifest{
		Name:           HostName,
		Description:    "souls.house companion Chrome bridge",
		Path:           binaryPath,
		Type:           "stdio",
		AllowedOrigins: allowedOrigins(StoreExtensionID),
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", nil, err
	}
	data = append(data, '\n')

	written := make([]string, 0, len(paths))
	for _, p := range paths {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			return "", nil, err
		}
		if err := writeManifestAtomic(p, data); err != nil {
			return "", nil, err
		}
		written = append(written, p)
	}
	return extDir, written, nil
}

func writeManifestAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".house.souls.companion-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0644); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("refusing to overwrite symlink native messaging manifest")
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
