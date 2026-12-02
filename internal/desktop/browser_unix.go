//go:build unix

package desktop

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// launchBrowser starts the resident Chrome on profile without activating it.
func (s *Supervisor) launchBrowser(ctx context.Context, profile string) error {
	if s.BrowserLaunch != nil {
		return s.BrowserLaunch(ctx, profile)
	}
	opener := s.Opener
	if opener == "" {
		opener = "/usr/bin/open"
	}
	cmd := exec.CommandContext(ctx, opener, "-g", "-n", "-a", "Google Chrome", "--args",
		"--user-data-dir="+profile,
		"--remote-debugging-port=0",
		"--remote-debugging-address=127.0.0.1",
		"--no-first-run", "--no-default-browser-check",
		"--no-startup-window")
	cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=en_US.UTF-8"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd.Run()
}

// browserEndpoint reads the DevTools endpoint the resident browser published.
func browserEndpoint(profile string) (string, error) {
	if err := privateDir(profile); err != nil {
		return "", err
	}
	f, err := os.OpenFile(filepath.Join(profile, activePortFile), os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > 256 {
		return "", errors.New("DevToolsActivePort must be a small regular file")
	}
	if stat, ok := st.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Geteuid()) {
		return "", errors.New("DevToolsActivePort has the wrong owner")
	}
	data, err := io.ReadAll(io.LimitReader(f, 257))
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		return "", errors.New("malformed DevToolsActivePort")
	}
	port, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	path := strings.TrimSpace(lines[1])
	if err != nil || port < 1 || port > 65535 || !browserPathPattern.MatchString(path) {
		return "", errors.New("malformed DevToolsActivePort")
	}
	return "ws://127.0.0.1:" + strconv.Itoa(port) + path, nil
}
