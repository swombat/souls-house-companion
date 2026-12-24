//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/systray"
	"github.com/swombat/souls-house-companion/internal/client"
	"github.com/swombat/souls-house-companion/internal/service"
	"github.com/swombat/souls-house-companion/internal/volumes"
	"github.com/swombat/souls-house-companion/internal/winres"
)

const (
	pausedMarkerFile = "paused"
)

type appController struct {
	stateDir   string
	rootCtx    context.Context
	rootStop   context.CancelFunc
	done       chan struct{}
	trayReady  atomic.Bool
	httpClient *http.Client
	saveState  func(string, client.State) error
	revokeMu   sync.Mutex
	stateMu    sync.Mutex

	mu                sync.Mutex
	hwnd              uintptr
	mPause            *systray.MenuItem
	statusText        string
	pairCode          string
	pairURL           string
	pairStatus        string
	pairing           bool
	connected         bool
	paused            bool
	memPaused         bool
	paired            bool
	revokePending     bool
	memRevokePending  bool
	revokeNeedsManual bool
	stateSaveFailed   bool
	disconnecting     bool
	houseURL          string
	deviceID          string
	folders           []volumes.WindowsFolder
	serviceStop       context.CancelFunc
	serviceWake       chan struct{}
}

func (a *appController) newClient(handler client.Handler) *client.Client {
	c := client.New(handler)
	if a.httpClient != nil {
		c.HTTP = a.httpClient
	}
	return c
}

func (a *appController) saveDiskState(st client.State) error {
	if a.saveState != nil {
		return a.saveState(a.stateDir, st)
	}
	return client.Save(a.stateDir, st)
}

// saveSessionState persists credential/policy updates from RunOnce while
// preserving any newer local Pause, RevokePending, or Uninstalled state.
func (a *appController) saveSessionState(s client.State) error {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	cur, err := client.Load(a.stateDir)
	if err != nil && !errors.Is(err, client.ErrStateNotFound) {
		return err
	}
	if err == nil {
		if cur.Uninstalled {
			return client.ErrAuthority
		}
		if cur.Paused {
			s.Paused = true
		}
		if cur.RevokePending {
			s.RevokePending = true
			s.Paused = true
		}
	}
	a.mu.Lock()
	if a.memPaused {
		s.Paused = true
	}
	if a.memRevokePending {
		s.RevokePending = true
		s.Paused = true
	}
	a.mu.Unlock()
	return a.saveDiskState(s)
}

func newAppController(stateDir string) *appController {
	ctx, stop := context.WithCancel(context.Background())
	a := &appController{
		stateDir:    stateDir,
		rootCtx:     ctx,
		rootStop:    stop,
		done:        make(chan struct{}),
		houseURL:    "https://souls.house",
		statusText:  "Starting...",
		serviceWake: make(chan struct{}, 1),
	}
	a.reloadDiskState()
	return a
}

func (a *appController) shutdown() {
	a.rootStop()
	select {
	case <-a.done:
	default:
		close(a.done)
	}
}

func (a *appController) wakeService() {
	select {
	case a.serviceWake <- struct{}{}:
	default:
	}
}

func (a *appController) reloadDiskState() {
	cfgPath := filepath.Join(a.stateDir, volumes.WindowsFoldersFile)
	var folders []volumes.WindowsFolder
	if f, err := os.Open(cfgPath); err == nil {
		if cfg, err := volumes.ParseWindowsFoldersConfig(f); err == nil {
			folders = cfg.Folders
		}
		f.Close()
	}
	st, err := client.Load(a.stateDir)
	_, pauseMarkerErr := os.Lstat(filepath.Join(a.stateDir, pausedMarkerFile))
	markerPaused := pauseMarkerErr == nil

	a.mu.Lock()
	a.folders = folders
	if err == nil && !st.Uninstalled && st.DeviceID != "" && st.Credential != "" {
		a.paired = true
		a.deviceID = st.DeviceID
		if st.URL != "" {
			a.houseURL = st.URL
		}
		a.revokePending = a.memRevokePending || st.RevokePending
		a.paused = a.memPaused || st.Paused || markerPaused || a.revokePending
		if a.revokePending {
			a.connected = false
			if a.disconnecting {
				a.statusText = "Disconnecting from " + a.houseURL + " (revoking device)..."
			} else if a.stateSaveFailed {
				a.statusText = "Paused for this run — could not save disconnect state (may not survive restart)"
			} else if a.revokeNeedsManual {
				a.statusText = "Local access paused — revoke this device in your house (" + strings.TrimRight(a.houseURL, "/") + "/computers)"
			} else {
				a.statusText = "Disconnect pending — waiting to reach " + a.houseURL + " to revoke (access paused)"
			}
		} else if a.paused {
			a.connected = false
			if a.stateSaveFailed {
				a.statusText = "Paused for this run — could not save pause state (may not survive restart)"
			} else {
				a.statusText = "Paused"
			}
		} else if a.connected {
			a.statusText = "Connected to " + a.houseURL
		} else {
			a.statusText = "Connecting to " + a.houseURL + "..."
		}
	} else if err == nil || errors.Is(err, client.ErrStateNotFound) {
		if markerPaused {
			_ = os.Remove(filepath.Join(a.stateDir, pausedMarkerFile))
		}
		a.paired = false
		a.connected = false
		a.paused = false
		a.memPaused = false
		a.revokePending = false
		a.memRevokePending = false
		a.revokeNeedsManual = false
		a.stateSaveFailed = false
		a.deviceID = ""
		if len(folders) == 0 {
			a.statusText = "Not paired — choose a folder to share, then pair with your house."
		} else {
			a.statusText = "Not paired — click Pair with house to connect."
		}
	} else {
		// Transient Load failure: preserve in-memory pause/revoke intent and fail closed.
		a.connected = false
		a.revokePending = a.memRevokePending
		a.paused = a.memPaused || markerPaused || a.revokePending
		if a.revokePending {
			if a.disconnecting {
				a.statusText = "Disconnecting from " + a.houseURL + " (revoking device)..."
			} else if a.stateSaveFailed {
				a.statusText = "Paused for this run — could not save disconnect state (may not survive restart)"
			} else if a.revokeNeedsManual {
				a.statusText = "Local access paused — revoke this device in your house (" + strings.TrimRight(a.houseURL, "/") + "/computers)"
			} else {
				a.statusText = "Disconnect pending — waiting to reach " + a.houseURL + " to revoke (access paused)"
			}
		} else if a.paused {
			if a.stateSaveFailed {
				a.statusText = "Paused for this run — could not save pause state (may not survive restart)"
			} else {
				a.statusText = "Paused"
			}
		}
	}
	a.mu.Unlock()
}

func (a *appController) snapshotVisualState() (status string, mark winres.Mark, paired bool, paused bool, revokePending bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.revokePending {
		if a.stateSaveFailed {
			return "Disconnect save failed (paused for this run)", winres.MarkPaused, a.paired, true, true
		}
		if a.revokeNeedsManual {
			return "Revoke in house (access paused)", winres.MarkPaused, a.paired, true, true
		}
		return "Disconnect pending (paused)", winres.MarkPaused, a.paired, true, true
	}
	if a.paused {
		if a.stateSaveFailed {
			return "Paused for this run (save failed)", winres.MarkPaused, a.paired, true, false
		}
		return "Paused", winres.MarkPaused, a.paired, true, false
	}
	if a.connected {
		return "Connected", winres.MarkRunning, a.paired, false, false
	}
	if a.paired {
		return "Connecting", winres.MarkDisconnected, true, false, false
	}
	return "Not paired", winres.MarkDisconnected, false, false, false
}

func (a *appController) addFolder(rawPath string) error {
	canon, err := volumes.ValidateWindowsFolderPath(rawPath)
	if err != nil {
		return err
	}
	cfgPath := filepath.Join(a.stateDir, volumes.WindowsFoldersFile)
	cfg := volumes.WindowsFoldersConfig{Version: 1}
	if f, err := os.Open(cfgPath); err == nil {
		if parsed, err := volumes.ParseWindowsFoldersConfig(f); err == nil {
			cfg = parsed
		}
		f.Close()
	}
	for _, existing := range cfg.Folders {
		if strings.EqualFold(existing.Path, canon) {
			a.reloadDiskState()
			a.postToWindow(wmAppRefresh)
			return nil
		}
	}
	cfg.Folders = append(cfg.Folders, volumes.WindowsFolder{Path: canon})
	if err := volumes.SaveWindowsFoldersConfig(cfgPath, cfg); err != nil {
		return err
	}
	a.reloadDiskState()
	a.postToWindow(wmAppRefresh)
	a.updateTrayVisuals()
	return nil
}

func (a *appController) removeFolder(index int) error {
	a.mu.Lock()
	if index < 0 || index >= len(a.folders) {
		a.mu.Unlock()
		return nil
	}
	target := a.folders[index].Path
	a.mu.Unlock()

	cfgPath := filepath.Join(a.stateDir, volumes.WindowsFoldersFile)
	f, err := os.Open(cfgPath)
	if err != nil {
		return err
	}
	cfg, err := volumes.ParseWindowsFoldersConfig(f)
	f.Close()
	if err != nil {
		return err
	}
	kept := make([]volumes.WindowsFolder, 0, len(cfg.Folders))
	for _, item := range cfg.Folders {
		if !strings.EqualFold(item.Path, target) {
			kept = append(kept, item)
		}
	}
	cfg.Folders = kept
	if err := volumes.SaveWindowsFoldersConfig(cfgPath, cfg); err != nil {
		return err
	}
	a.reloadDiskState()
	a.postToWindow(wmAppRefresh)
	a.updateTrayVisuals()
	return nil
}

func (a *appController) togglePause() {
	a.stateMu.Lock()
	a.mu.Lock()
	if !a.paired || a.revokePending || a.memRevokePending {
		a.mu.Unlock()
		a.stateMu.Unlock()
		return
	}
	wantPause := !a.paused
	stop := a.serviceStop
	if wantPause {
		a.memPaused = true
		a.paused = true
		a.connected = false
	}
	a.mu.Unlock()

	if wantPause {
		if stop != nil {
			stop()
		}
		if st, err := client.Load(a.stateDir); err == nil {
			st.Paused = true
			saveErr := a.saveDiskState(st)
			a.mu.Lock()
			a.stateSaveFailed = saveErr != nil
			a.mu.Unlock()
		} else {
			a.mu.Lock()
			a.stateSaveFailed = true
			a.mu.Unlock()
		}
		a.stateMu.Unlock()
	} else {
		st, err := client.Load(a.stateDir)
		if err != nil || st.RevokePending {
			a.stateMu.Unlock()
			a.reloadDiskState()
			a.postToWindow(wmAppRefresh)
			a.updateTrayVisuals()
			return
		}
		st.Paused = false
		if err := a.saveDiskState(st); err != nil {
			a.mu.Lock()
			a.stateSaveFailed = true
			a.mu.Unlock()
			a.stateMu.Unlock()
			a.reloadDiskState()
			a.postToWindow(wmAppRefresh)
			a.updateTrayVisuals()
			return
		}
		if err := os.Remove(filepath.Join(a.stateDir, pausedMarkerFile)); err != nil && !os.IsNotExist(err) {
			st.Paused = true
			saveErr := a.saveDiskState(st)
			a.mu.Lock()
			a.stateSaveFailed = saveErr != nil
			a.mu.Unlock()
			a.stateMu.Unlock()
			a.reloadDiskState()
			a.postToWindow(wmAppRefresh)
			a.updateTrayVisuals()
			return
		}
		a.mu.Lock()
		if !a.memRevokePending {
			a.memPaused = false
			a.paused = false
			a.stateSaveFailed = false
		}
		a.mu.Unlock()
		a.stateMu.Unlock()
		a.wakeService()
	}
	a.reloadDiskState()
	a.postToWindow(wmAppRefresh)
	a.updateTrayVisuals()
}

func (a *appController) disconnect() {
	a.mu.Lock()
	stop := a.serviceStop
	a.connected = false
	a.memPaused = true
	a.paused = true
	a.memRevokePending = true
	a.revokePending = true
	a.revokeNeedsManual = false
	a.mu.Unlock()
	if stop != nil {
		stop()
	}
	if err := a.tryCompleteRevoke(a.rootCtx, 10*time.Second); err != nil {
		a.wakeService()
	}
}

func (a *appController) tryCompleteRevoke(parentCtx context.Context, timeout time.Duration) error {
	a.revokeMu.Lock()
	defer a.revokeMu.Unlock()

	a.mu.Lock()
	a.disconnecting = true
	a.connected = false
	a.memPaused = true
	a.paused = true
	a.memRevokePending = true
	a.revokePending = true
	a.mu.Unlock()
	a.reloadDiskState()
	a.postToWindow(wmAppRefresh)
	a.updateTrayVisuals()

	defer func() {
		a.mu.Lock()
		a.disconnecting = false
		a.mu.Unlock()
		a.reloadDiskState()
		a.postToWindow(wmAppRefresh)
		a.updateTrayVisuals()
	}()

	a.stateMu.Lock()
	st, err := client.Load(a.stateDir)
	if errors.Is(err, client.ErrStateNotFound) {
		_ = os.Remove(filepath.Join(a.stateDir, pausedMarkerFile))
		a.mu.Lock()
		a.memRevokePending = false
		a.memPaused = false
		a.stateSaveFailed = false
		a.mu.Unlock()
		a.stateMu.Unlock()
		return nil
	}
	if err != nil {
		a.mu.Lock()
		a.stateSaveFailed = true
		a.mu.Unlock()
		a.stateMu.Unlock()
		return err
	}
	if st.Uninstalled || st.DeviceID == "" || st.Credential == "" {
		_ = os.Remove(filepath.Join(a.stateDir, pausedMarkerFile))
		a.mu.Lock()
		a.memRevokePending = false
		a.memPaused = false
		a.stateSaveFailed = false
		a.mu.Unlock()
		a.stateMu.Unlock()
		return nil
	}
	// Persist local pause and pending-revoke atomically in state.json before
	// touching the network. Never discard the credential until revoke succeeds.
	if !st.Paused || !st.RevokePending {
		st.Paused = true
		st.RevokePending = true
		if err := a.saveDiskState(st); err != nil {
			a.mu.Lock()
			a.stateSaveFailed = true
			a.mu.Unlock()
			a.stateMu.Unlock()
			return err
		}
	}
	a.mu.Lock()
	a.stateSaveFailed = false
	a.mu.Unlock()
	a.stateMu.Unlock()

	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	cl := a.newClient(nil)
	err = cl.Revoke(ctx, st)
	if errors.Is(err, client.ErrAuthority) && st.PendingSession != "" {
		// Disconnect may have cancelled an in-flight /session refresh after the
		// house already rotated the credential. Replay the persisted request_id
		// without opening any WebSocket/operation channel, then retry Revoke.
		recErr := cl.RecoverSession(ctx, &st)
		if recErr == nil {
			a.stateMu.Lock()
			st.Paused = true
			st.RevokePending = true
			saveErr := a.saveDiskState(st)
			a.stateMu.Unlock()
			if saveErr != nil {
				cancel()
				a.mu.Lock()
				a.stateSaveFailed = true
				a.mu.Unlock()
				return saveErr
			}
			err = cl.Revoke(ctx, st)
		} else {
			err = recErr
		}
	}
	cancel()
	if err != nil {
		if errors.Is(err, client.ErrAuthority) {
			a.mu.Lock()
			a.revokeNeedsManual = true
			a.mu.Unlock()
		}
		return err
	}

	a.stateMu.Lock()
	if latest, loadErr := client.Load(a.stateDir); loadErr == nil {
		st = latest
	}
	st.Paused = true
	st.RevokePending = false
	st.Uninstalled = true
	st.Credential = ""
	st.DeviceID = ""
	st.PendingSession = ""
	if err := a.saveDiskState(st); err != nil {
		a.mu.Lock()
		a.stateSaveFailed = true
		a.mu.Unlock()
		a.stateMu.Unlock()
		return err
	}
	_ = os.Remove(filepath.Join(a.stateDir, pausedMarkerFile))
	a.mu.Lock()
	a.memRevokePending = false
	a.memPaused = false
	a.revokeNeedsManual = false
	a.revokePending = false
	a.paused = false
	a.stateSaveFailed = false
	a.paired = false
	a.connected = false
	a.deviceID = ""
	a.mu.Unlock()
	a.stateMu.Unlock()
	return nil
}

func (a *appController) runPairingFlow(ctx context.Context, houseURL string) {
	a.mu.Lock()
	if a.pairing || a.paired || a.revokePending {
		a.mu.Unlock()
		return
	}
	a.pairing = true
	a.pairCode = ""
	a.pairURL = ""
	a.pairStatus = "Starting pairing..."
	a.houseURL = strings.TrimSpace(houseURL)
	a.mu.Unlock()
	a.postToWindow(wmAppRefresh)

	defer func() {
		a.mu.Lock()
		a.pairing = false
		a.mu.Unlock()
		a.postToWindow(wmAppRefresh)
		a.updateTrayVisuals()
	}()

	mounts, snap, err := volumes.LoadSystem()
	if err != nil {
		a.setPairStatus("Could not inspect shared folders: " + err.Error())
		return
	}
	snap.Close()
	var specs []string
	for _, m := range mounts {
		if m.Denied == "" && m.Key != "" {
			specs = append(specs, m.Key)
		}
	}
	if len(specs) == 0 {
		a.setPairStatus("Choose at least one folder first before pairing.")
		return
	}
	offers, err := client.PairOffers(mounts, specs)
	if err != nil {
		a.setPairStatus("Invalid folder offer: " + err.Error())
		return
	}
	host, _ := os.Hostname()
	if host == "" {
		host = "Windows PC"
	}
	// Stop any prior service session while enrolling.
	a.mu.Lock()
	if a.serviceStop != nil {
		a.serviceStop()
	}
	a.mu.Unlock()

	computersURL := strings.TrimRight(strings.TrimSpace(houseURL), "/") + "/computers"
	state, err := a.newClient(nil).Pair(ctx, client.PairRequest{
		URL:    strings.TrimSpace(houseURL),
		Name:   host,
		Offers: offers,
		OnCode: func(code string, _ time.Time) {
			a.mu.Lock()
			a.pairCode = code
			a.pairURL = computersURL
			a.pairStatus = fmt.Sprintf("Code: %s — approve in your browser.", code)
			a.mu.Unlock()
			a.postToWindow(wmAppRefresh)
			openURLInBrowser(computersURL)
		},
	})
	if err != nil {
		a.setPairStatus("Pairing did not complete: " + err.Error())
		return
	}
	state.Paused = false
	state.RevokePending = false
	state.Uninstalled = false
	a.stateMu.Lock()
	if err := a.saveDiskState(state); err != nil {
		a.stateMu.Unlock()
		a.setPairStatus("Paired, but could not save state: " + err.Error())
		return
	}
	_ = os.Remove(filepath.Join(a.stateDir, pausedMarkerFile))
	paired := "Paired successfully."
	if client.SetLaterResidents(a.stateDir, state, true) == nil {
		paired = "Paired. Residents you add to this computer later can be given what everyone on it has now."
	}

	a.mu.Lock()
	a.memPaused = false
	a.memRevokePending = false
	a.stateSaveFailed = false
	a.pairCode = ""
	a.pairURL = ""
	a.pairStatus = paired
	a.mu.Unlock()
	a.stateMu.Unlock()
	a.reloadDiskState()
	a.wakeService()
}

func (a *appController) setPairStatus(msg string) {
	a.mu.Lock()
	a.pairStatus = msg
	a.mu.Unlock()
	a.postToWindow(wmAppRefresh)
}

func (a *appController) startServiceLoop() {
	go func() {
		backoff := 2 * time.Second
		for a.rootCtx.Err() == nil {
			state, err := client.Load(a.stateDir)
			_, pausedErr := os.Lstat(filepath.Join(a.stateDir, pausedMarkerFile))
			a.mu.Lock()
			memRevokePending := a.memRevokePending
			memPaused := a.memPaused
			revokeNeedsManual := a.revokeNeedsManual
			a.mu.Unlock()
			if err == nil && !state.Uninstalled && state.DeviceID != "" && state.Credential != "" && (state.RevokePending || memRevokePending) && !revokeNeedsManual {
				a.mu.Lock()
				a.connected = false
				a.mu.Unlock()
				if a.tryCompleteRevoke(a.rootCtx, 10*time.Second) == nil {
					backoff = 2 * time.Second
					continue
				}
				select {
				case <-a.serviceWake:
					backoff = 2 * time.Second
				case <-time.After(backoff):
					backoff = min(backoff*2, 15*time.Second)
				case <-a.rootCtx.Done():
					return
				}
				continue
			}
			if err != nil || state.Uninstalled || state.DeviceID == "" || state.Credential == "" || state.Paused || state.RevokePending || pausedErr == nil || memPaused || memRevokePending {
				a.mu.Lock()
				a.connected = false
				a.mu.Unlock()
				a.reloadDiskState()
				a.postToWindow(wmAppRefresh)
				a.updateTrayVisuals()
				select {
				case <-a.serviceWake:
				case <-time.After(3 * time.Second):
				case <-a.rootCtx.Done():
					return
				}
				continue
			}
			lock, err := client.Lock(a.stateDir)
			if err != nil {
				select {
				case <-time.After(3 * time.Second):
				case <-a.rootCtx.Done():
					return
				}
				continue
			}
			runCtx, runStop := context.WithCancel(a.rootCtx)
			a.mu.Lock()
			a.serviceStop = runStop
			a.connected = false
			a.mu.Unlock()
			a.reloadDiskState()
			a.postToWindow(wmAppRefresh)
			a.updateTrayVisuals()

			exe, _ := os.Executable()
			protected := []string{a.stateDir}
			if exe != "" {
				protected = append(protected, exe)
			}
			for _, name := range []string{"state.json", volumes.WindowsFoldersFile, "lock", pausedMarkerFile, client.LaterResidentsFile} {
				p := filepath.Join(a.stateDir, name)
				if _, err := os.Lstat(p); err == nil {
					protected = append(protected, p)
				}
			}
			handler := &service.Handler{ProtectedPaths: protected}
			c := a.newClient(handler)
			c.Save = a.saveSessionState
			c.OnReady = func() {
				if _, err := os.Lstat(filepath.Join(a.stateDir, pausedMarkerFile)); err == nil {
					return
				}
				if cur, err := client.Load(a.stateDir); err != nil || cur.Paused || cur.RevokePending || cur.Uninstalled {
					return
				}
				a.mu.Lock()
				if runCtx.Err() == nil && !a.paused && !a.memPaused && !a.revokePending && !a.memRevokePending {
					a.connected = true
					a.statusText = "Connected to " + state.URL
					backoff = 2 * time.Second
				}
				a.mu.Unlock()
				a.postToWindow(wmAppRefresh)
				a.updateTrayVisuals()
			}
			_, snap, snapErr := volumes.LoadSystem()
			if snapErr != nil {
				runStop()
				lock.Close()
				select {
				case <-time.After(3 * time.Second):
				case <-a.rootCtx.Done():
					return
				}
				continue
			}
			connectionLaterResidents := state.LaterResidents
			c.BeforeDelivery = func() error {
				a.mu.Lock()
				localPaused := a.paused || a.memPaused || a.revokePending || a.memRevokePending
				a.mu.Unlock()
				if localPaused {
					return errors.New("locally paused")
				}
				if _, err := os.Lstat(filepath.Join(a.stateDir, pausedMarkerFile)); !os.IsNotExist(err) {
					return errors.New("locally paused")
				}
				if err := snap.Validate(); err != nil {
					return err
				}
				cur, err := client.Load(a.stateDir)
				if err != nil || cur.Paused || cur.RevokePending || cur.Uninstalled {
					return errors.New("locally paused")
				}
				if cur.LaterResidents != connectionLaterResidents {
					return errors.New("local authority changed")
				}
				return nil
			}

			runErr := c.RunOnce(runCtx, &state)
			snap.Close()
			runStop()
			lock.Close()

			a.mu.Lock()
			a.serviceStop = nil
			a.connected = false
			a.mu.Unlock()
			a.reloadDiskState()
			a.postToWindow(wmAppRefresh)
			a.updateTrayVisuals()

			if errors.Is(runErr, context.Canceled) {
				backoff = 2 * time.Second
				continue
			}
			select {
			case <-a.serviceWake:
				backoff = 2 * time.Second
			case <-time.After(backoff):
				backoff = min(backoff*2, 30*time.Second)
			case <-a.rootCtx.Done():
				return
			}
		}
	}()
}
