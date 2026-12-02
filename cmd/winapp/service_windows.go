//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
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

type appController struct {
	stateDir  string
	rootCtx   context.Context
	rootStop  context.CancelFunc
	done      chan struct{}
	trayReady atomic.Bool

	mu          sync.Mutex
	hwnd        uintptr
	mPause      *systray.MenuItem
	statusText  string
	pairCode    string
	pairURL     string
	pairStatus  string
	pairing     bool
	connected   bool
	paused      bool
	paired      bool
	houseURL    string
	deviceID    string
	folders     []volumes.WindowsFolder
	serviceStop context.CancelFunc
	serviceWake chan struct{}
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
	_, pauseMarkerErr := os.Lstat(filepath.Join(a.stateDir, "paused"))
	markerPaused := pauseMarkerErr == nil

	a.mu.Lock()
	a.folders = folders
	if err == nil && !st.Uninstalled && st.DeviceID != "" && st.Credential != "" {
		a.paired = true
		a.deviceID = st.DeviceID
		if st.URL != "" {
			a.houseURL = st.URL
		}
		a.paused = st.Paused || markerPaused
		if a.paused {
			a.connected = false
			a.statusText = "Paused"
		} else if a.connected {
			a.statusText = "Connected to " + a.houseURL
		} else {
			a.statusText = "Connecting to " + a.houseURL + "..."
		}
	} else {
		a.paired = false
		a.connected = false
		a.paused = false
		a.deviceID = ""
		if len(folders) == 0 {
			a.statusText = "Not paired — choose a folder to share, then pair with your house."
		} else {
			a.statusText = "Not paired — click Pair with house to connect."
		}
	}
	a.mu.Unlock()
}

func (a *appController) snapshotVisualState() (status string, mark winres.Mark, paused bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.paused {
		return "Paused", winres.MarkPaused, true
	}
	if a.connected {
		return "Connected", winres.MarkRunning, false
	}
	if a.paired {
		return "Reconnecting", winres.MarkDisconnected, false
	}
	return "Not paired", winres.MarkDisconnected, false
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
	a.mu.Lock()
	if !a.paired {
		a.mu.Unlock()
		return
	}
	wantPause := !a.paused
	stop := a.serviceStop
	a.mu.Unlock()

	if wantPause {
		_ = os.WriteFile(filepath.Join(a.stateDir, "paused"), []byte("paused\n"), 0600)
		if stop != nil {
			stop()
		}
		if st, err := client.Load(a.stateDir); err == nil {
			st.Paused = true
			_ = client.Save(a.stateDir, st)
		}
	} else {
		_ = os.Remove(filepath.Join(a.stateDir, "paused"))
		if st, err := client.Load(a.stateDir); err == nil {
			st.Paused = false
			_ = client.Save(a.stateDir, st)
		}
		a.wakeService()
	}
	a.reloadDiskState()
	a.postToWindow(wmAppRefresh)
	a.updateTrayVisuals()
}

func (a *appController) disconnect() {
	a.mu.Lock()
	stop := a.serviceStop
	a.mu.Unlock()
	if stop != nil {
		stop()
	}
	_ = os.WriteFile(filepath.Join(a.stateDir, "paused"), []byte("paused\n"), 0600)
	if st, err := client.Load(a.stateDir); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = client.New(nil).Revoke(ctx, st)
		cancel()
		st.Paused = true
		st.Uninstalled = true
		st.Credential = ""
		st.DeviceID = ""
		_ = client.Save(a.stateDir, st)
	}
	a.reloadDiskState()
	a.postToWindow(wmAppRefresh)
	a.updateTrayVisuals()
}

func (a *appController) runPairingFlow(ctx context.Context, houseURL string) {
	a.mu.Lock()
	if a.pairing {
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
	state, err := client.New(nil).Pair(ctx, client.PairRequest{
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
	state.Uninstalled = false
	_ = client.Save(a.stateDir, state)
	_ = os.Remove(filepath.Join(a.stateDir, "paused"))

	a.mu.Lock()
	a.pairCode = ""
	a.pairURL = ""
	a.pairStatus = "Paired successfully."
	a.mu.Unlock()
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
			_, pausedErr := os.Lstat(filepath.Join(a.stateDir, "paused"))
			if err != nil || state.Uninstalled || state.DeviceID == "" || state.Credential == "" || state.Paused || pausedErr == nil {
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
			a.connected = true
			a.statusText = "Connected to " + state.URL
			a.mu.Unlock()
			a.postToWindow(wmAppRefresh)
			a.updateTrayVisuals()

			exe, _ := os.Executable()
			protected := []string{a.stateDir}
			if exe != "" {
				protected = append(protected, exe)
			}
			for _, name := range []string{"state.json", volumes.WindowsFoldersFile, "lock"} {
				p := filepath.Join(a.stateDir, name)
				if _, err := os.Lstat(p); err == nil {
					protected = append(protected, p)
				}
			}
			handler := &service.Handler{ProtectedPaths: protected}
			c := client.New(handler)
			c.Save = func(s client.State) error { return client.Save(a.stateDir, s) }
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
			c.BeforeDelivery = func() error {
				if _, err := os.Lstat(filepath.Join(a.stateDir, "paused")); !os.IsNotExist(err) {
					return errors.New("locally paused")
				}
				if err := snap.Validate(); err != nil {
					return err
				}
				cur, err := client.Load(a.stateDir)
				if err != nil || cur.Paused {
					return errors.New("locally paused")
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
