//go:build unix

package desktop

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func terminateProcessGroup(pgid int) {
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
}

func killProcessGroup(pgid int) {
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
}

// checkBinary refuses a binary (or its helper) that someone other than the
// owner could have replaced.
func checkBinary(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("absolute path required")
	}
	dir := filepath.Dir(path)
	for _, p := range []string{dir, path, filepath.Join(dir, "agent-desktop-macos-helper")} {
		st, err := os.Lstat(p)
		if err != nil {
			if p != path && p != dir && errors.Is(err, os.ErrNotExist) {
				continue // the helper is optional on other platforms/builds
			}
			return err
		}
		stat, ok := st.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != uint32(os.Geteuid()) || st.Mode().Perm()&0022 != 0 {
			return errors.New("agent-desktop must be owned by this user and not group/world writable")
		}
		if p == dir && !st.IsDir() || p != dir && !st.Mode().IsRegular() {
			return errors.New("agent-desktop path has the wrong type")
		}
	}
	return nil
}
