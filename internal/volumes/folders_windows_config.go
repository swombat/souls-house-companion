package volumes

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	WindowsFoldersFile     = "folders.json"
	maxWindowsFolders      = 64
	maxWindowsFoldersBytes = 64 << 10
	maxWindowsPathBytes    = 4095
)

var (
	ErrInvalidWindowsFolder = errors.New("volumes: invalid Windows folder path")
)

// WindowsFolder is one user-chosen folder root in folders.json.
type WindowsFolder struct {
	Path  string `json:"path"`
	Label string `json:"label,omitempty"`
}

// WindowsFoldersConfig is persisted in %LOCALAPPDATA%\souls.house\companion\folders.json.
type WindowsFoldersConfig struct {
	Version int             `json:"version"`
	Folders []WindowsFolder `json:"folders"`
}

// ValidateWindowsFolderPath validates and canonicalizes an absolute Windows
// drive-letter folder path. It refuses UNC paths, extended/device namespaces
// (\\?\, \\.\), forward slashes, drive-relative paths, alternate data streams,
// traversal segments, trailing dots/spaces, and reserved DOS device names.
func ValidateWindowsFolderPath(raw string) (string, error) {
	if len(raw) < 3 || len(raw) > maxWindowsPathBytes {
		return "", ErrInvalidWindowsFolder
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == '/' {
			return "", ErrInvalidWindowsFolder
		}
	}
	drive := raw[0]
	if !((drive >= 'A' && drive <= 'Z') || (drive >= 'a' && drive <= 'z')) || raw[1] != ':' || raw[2] != '\\' {
		return "", ErrInvalidWindowsFolder
	}
	if drive >= 'a' && drive <= 'z' {
		drive -= 'a' - 'A'
	}
	rest := raw[3:]
	if rest == "" {
		return string(drive) + `:\`, nil
	}
	if strings.HasSuffix(rest, `\`) {
		return "", ErrInvalidWindowsFolder
	}
	parts := strings.Split(rest, `\`)
	for _, part := range parts {
		if err := ValidateWindowsComponent(part); err != nil {
			return "", ErrInvalidWindowsFolder
		}
	}
	return string(drive) + `:\` + strings.Join(parts, `\`), nil
}

// ValidateWindowsComponent checks one path segment against Windows reserved
// names, ADS colons, wildcard/forbidden characters, and trailing dot/space
// stripping hazards.
func ValidateWindowsComponent(part string) error {
	if part == "" || part == "." || part == ".." {
		return ErrInvalidWindowsFolder
	}
	if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
		return ErrInvalidWindowsFolder
	}
	for i := 0; i < len(part); i++ {
		c := part[i]
		if c < 0x20 {
			return ErrInvalidWindowsFolder
		}
		switch c {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			return ErrInvalidWindowsFolder
		}
	}
	if isReservedWindowsDeviceName(part) {
		return ErrInvalidWindowsFolder
	}
	return nil
}

func isReservedWindowsDeviceName(part string) bool {
	base := part
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	base = strings.TrimRight(base, " ")
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}

// Validate checks a WindowsFoldersConfig for version, bounds, path syntax,
// and case-insensitive duplicate folder paths.
func (c WindowsFoldersConfig) Validate() error {
	if c.Version != 1 {
		return errors.New("volumes: folders.json version must be 1")
	}
	if len(c.Folders) > maxWindowsFolders {
		return errors.New("volumes: too many configured folders")
	}
	seen := make(map[string]bool, len(c.Folders))
	for _, f := range c.Folders {
		canon, err := ValidateWindowsFolderPath(f.Path)
		if err != nil {
			return err
		}
		lower := strings.ToLower(canon)
		if seen[lower] {
			return errors.New("volumes: duplicate configured folder")
		}
		seen[lower] = true
	}
	return nil
}

// WindowsFolderKey derives a stable volume key from volume+file identity and
// canonical folder path.
func WindowsFolderKey(uuid, canonicalPath string) string {
	sum := sha256.Sum256([]byte(uuid + "\x00" + strings.ToLower(canonicalPath)))
	return "windows-folder:" + hex.EncodeToString(sum[:])
}

// WindowsMountID derives a deterministic non-zero uint64 mount identifier.
func WindowsMountID(uuid, canonicalPath string) uint64 {
	sum := sha256.Sum256([]byte(uuid + "\x00" + strings.ToLower(canonicalPath)))
	id := binary.BigEndian.Uint64(sum[:8])
	if id == 0 {
		return 1
	}
	return id
}

// ParseWindowsFoldersConfig strictly decodes folders.json.
func ParseWindowsFoldersConfig(r io.Reader) (WindowsFoldersConfig, error) {
	var cfg WindowsFoldersConfig
	d := json.NewDecoder(io.LimitReader(r, maxWindowsFoldersBytes+1))
	d.DisallowUnknownFields()
	if err := d.Decode(&cfg); err != nil {
		return WindowsFoldersConfig{}, err
	}
	if d.More() {
		return WindowsFoldersConfig{}, errors.New("volumes: trailing data in folders.json")
	}
	if err := cfg.Validate(); err != nil {
		return WindowsFoldersConfig{}, err
	}
	for i := range cfg.Folders {
		canon, _ := ValidateWindowsFolderPath(cfg.Folders[i].Path)
		cfg.Folders[i].Path = canon
	}
	return cfg, nil
}

// SaveWindowsFoldersConfig atomically writes folders.json after validation.
func SaveWindowsFoldersConfig(path string, cfg WindowsFoldersConfig) error {
	if cfg.Version == 0 {
		cfg.Version = 1
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	norm := WindowsFoldersConfig{Version: 1, Folders: make([]WindowsFolder, len(cfg.Folders))}
	for i, f := range cfg.Folders {
		canon, _ := ValidateWindowsFolderPath(f.Path)
		norm.Folders[i] = WindowsFolder{Path: canon, Label: f.Label}
	}
	data, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".folders-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
