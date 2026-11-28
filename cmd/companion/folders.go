package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/swombat/souls-house-companion/internal/volumes"
)

// foldersCommand manages user-chosen Windows folder roots in folders.json.
func foldersCommand(dir string, args []string, out io.Writer) error {
	if len(args) == 0 || isHelpFlag(args[0]) {
		fmt.Fprintln(out, "Usage: souls-house-companion folders <list|add|remove> [PATH]")
		return nil
	}
	cfgPath := filepath.Join(dir, volumes.WindowsFoldersFile)
	load := func() (volumes.WindowsFoldersConfig, error) {
		f, err := os.Open(cfgPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return volumes.WindowsFoldersConfig{Version: 1}, nil
			}
			return volumes.WindowsFoldersConfig{}, err
		}
		defer f.Close()
		return volumes.ParseWindowsFoldersConfig(f)
	}
	switch args[0] {
	case "list":
		cfg, err := load()
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(cfg)
	case "add":
		if len(args) < 2 {
			return newUserError("companion folders add: folder path required", nil)
		}
		canon, err := volumes.ValidateWindowsFolderPath(args[1])
		if err != nil {
			return newUserError("companion folders add: invalid Windows folder path", err)
		}
		cfg, err := load()
		if err != nil {
			return err
		}
		for _, f := range cfg.Folders {
			if strings.EqualFold(f.Path, canon) {
				return json.NewEncoder(out).Encode(cfg)
			}
		}
		cfg.Version = 1
		cfg.Folders = append(cfg.Folders, volumes.WindowsFolder{Path: canon})
		if err := volumes.SaveWindowsFoldersConfig(cfgPath, cfg); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(cfg)
	case "remove":
		if len(args) < 2 {
			return newUserError("companion folders remove: folder path required", nil)
		}
		canon, err := volumes.ValidateWindowsFolderPath(args[1])
		if err != nil {
			return newUserError("companion folders remove: invalid Windows folder path", err)
		}
		cfg, err := load()
		if err != nil {
			return err
		}
		kept := make([]volumes.WindowsFolder, 0, len(cfg.Folders))
		for _, f := range cfg.Folders {
			if !strings.EqualFold(f.Path, canon) {
				kept = append(kept, f)
			}
		}
		cfg.Version = 1
		cfg.Folders = kept
		if err := volumes.SaveWindowsFoldersConfig(cfgPath, cfg); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(cfg)
	default:
		return newUserError(fmt.Sprintf("companion folders: unknown subcommand %q", sanitizeToken(args[0])), nil)
	}
}
