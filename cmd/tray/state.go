//go:build linux

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// snapshot is what the tray shows. Anything unreadable is "not answering",
// never "running", and nothing is carried over from an earlier read.
type snapshot struct {
	reachable bool // the companion answered status and is enrolled
	paused    bool
	// active: its user service is actually running. Enrolled and not paused
	// is not enough on its own (Mira, #32): the service may never have been
	// installed, or may have stopped.
	active          bool
	hasResidents    bool
	commandsAllowed bool
	browserEnabled  bool
	quiet           bool // the companion said no resident's operation is running
}

func (s snapshot) mark() mark {
	switch {
	case !s.reachable:
		return markUnknown
	case s.paused:
		return markPaused
	case s.active:
		return markRunning
	default:
		return markUnknown
	}
}

// canToggle: Pause needs a running service, Resume needs a paused one.
func (s snapshot) canToggle() bool {
	return s.reachable && (s.paused || s.active)
}

// canToggleCommands: toggling commands requires an enrolled companion; turning
// commands on requires at least one paired resident in the local ceiling.
func (s snapshot) canToggleCommands() bool {
	if !s.reachable {
		return false
	}
	return s.commandsAllowed || s.hasResidents
}

// commandsToggleTitle returns the tray menu label for Run commands. When any
// resident is allowed (including a mixed per-resident ceiling), the tray offers
// only turning commands off, never widening to everyone.
func (s snapshot) commandsToggleTitle() string {
	if s.canToggleCommands() && s.commandsAllowed {
		return "Stop allowing commands"
	}
	return "Let residents run commands…"
}

func (s snapshot) canToggleBrowser() bool {
	return s.reachable
}

func (s snapshot) browserToggleTitle() string {
	if s.canToggleBrowser() && s.browserEnabled {
		return "Stop allowing Chrome"
	}
	return "Let residents use Chrome"
}

func (s snapshot) label() string {
	switch {
	case s.mark() == markRunning:
		return "Companion: running"
	case s.mark() == markPaused:
		return "Companion: paused"
	case s.reachable:
		return "Companion: not running"
	default:
		return "Companion: not answering"
	}
}

func (s snapshot) tooltip() string {
	return "souls.house: companion " + strings.TrimPrefix(s.label(), "Companion: ")
}

// parseStatus reads `souls-house-companion status --json` and whether the
// companion's user service is active. An unenrolled companion counts as not
// answering: there is nothing to pause or resume.
func parseStatus(out []byte, err error, active bool) snapshot {
	if err != nil {
		return snapshot{}
	}
	var st struct {
		Paused         *bool `json:"paused"`
		Enrolled       *bool `json:"enrolled"`
		BrowserEnabled bool  `json:"browser_enabled"`
		Busy           *bool `json:"busy"`
		Ceiling        struct {
			Residents []struct {
				Execute bool `json:"execute"`
			} `json:"residents"`
		} `json:"ceiling"`
	}
	if json.Unmarshal(out, &st) != nil || st.Paused == nil || st.Enrolled == nil || !*st.Enrolled {
		return snapshot{}
	}
	commandsAllowed := false
	for _, r := range st.Ceiling.Residents {
		if r.Execute {
			commandsAllowed = true
			break
		}
	}
	return snapshot{
		reachable:       true,
		paused:          *st.Paused,
		active:          active,
		hasResidents:    len(st.Ceiling.Residents) > 0,
		commandsAllowed: commandsAllowed,
		browserEnabled:  st.BrowserEnabled,
		quiet:           st.Busy != nil && !*st.Busy,
	}
}

type updateInfo struct {
	available bool
	latest    string
}

func (u updateInfo) menuTitle() string {
	if u.latest != "" {
		return "Update available (" + u.latest + ")"
	}
	return "Update available"
}

// parseUpdateCheck parses `souls-house-companion update --check --json`.
// Any error or malformed JSON yields no update available (fail quiet).
func parseUpdateCheck(out []byte, err error) updateInfo {
	if err != nil {
		return updateInfo{}
	}
	var res struct {
		Latest          string `json:"latest"`
		UpdateAvailable bool   `json:"update_available"`
	}
	if json.Unmarshal(out, &res) != nil || !res.UpdateAvailable || res.Latest == "" {
		return updateInfo{}
	}
	return updateInfo{available: true, latest: res.Latest}
}

// buildUpdateCommand constructs the command to run `souls-house-companion update`.
// When systemd-run is available, the update runs in its own transient user
// service unit outside souls-house-tray.service's cgroup so restarting the tray
// cannot kill the updater.
func buildUpdateCommand(ctx context.Context, companion string, systemdRunPath string) *exec.Cmd {
	if systemdRunPath != "" {
		return exec.CommandContext(ctx, systemdRunPath,
			"--user", "--collect", "--wait", "--quiet",
			"--property=Type=oneshot",
			"--description=Update souls.house Companion",
			"--", companion, "update",
		)
	}
	return exec.CommandContext(ctx, companion, "update")
}

func runCompanionUpdate(timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	sr, _ := exec.LookPath("systemd-run")
	cmd := buildUpdateCommand(ctx, companionPath(), sr)
	cmd.WaitDelay = time.Second
	return cmd.Output()
}

const companionUnit = "souls-house-companion.service"

// serviceActive asks the user manager; anything but "active" is not running.
func serviceActive() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", "--user", "is-active", companionUnit).Output()
	return err == nil && strings.TrimSpace(string(out)) == "active"
}

// companionPath prefers the companion beside the tray (they ship together),
// then PATH.
func companionPath() string {
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			beside := filepath.Join(filepath.Dir(resolved), "souls-house-companion")
			if info, err := os.Stat(beside); err == nil && info.Mode().IsRegular() {
				return beside
			}
		}
	}
	if p, err := exec.LookPath("souls-house-companion"); err == nil {
		return p
	}
	return "souls-house-companion"
}

func runCompanion(timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return exec.CommandContext(ctx, companionPath(), args...).Output()
}

// coordinator runs changes one at a time in the order asked for, and tells
// reads apart by generation so a status read from before or during a change
// never overwrites what was read after it (as the Mac menu's Coordinator).
type coordinator struct {
	mu         sync.Mutex
	generation int
	pending    int
	queue      chan func()
}

func newCoordinator() *coordinator {
	c := &coordinator{queue: make(chan func(), 16)}
	go func() {
		for work := range c.queue {
			work()
		}
	}()
	return c
}

func (c *coordinator) beginObservation() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation
}

func (c *coordinator) isCurrent(observed int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return observed == c.generation && c.pending == 0
}

func (c *coordinator) busy() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pending > 0
}

func (c *coordinator) change(work func() bool, done func(bool)) {
	c.mu.Lock()
	c.pending++
	c.generation++
	c.mu.Unlock()
	c.queue <- func() {
		ok := work()
		c.mu.Lock()
		c.pending--
		c.generation++
		c.mu.Unlock()
		done(ok)
	}
}
