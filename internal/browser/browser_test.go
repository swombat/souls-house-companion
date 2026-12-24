package browser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image/png"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/swombat/souls-house-companion/internal/policy"
)

// socketDir is a temp folder with a path short enough to hold a Unix socket.
// On a Mac, t.TempDir() is already longer than the 104 bytes a socket allows.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "shc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func grantBrowser(resident string) policy.Policy {
	return policy.Policy{Residents: []policy.Resident{{ID: resident, Browser: true}}}
}

func TestSwitchFailClosedAndAtomic(t *testing.T) {
	dir := socketDir(t)
	if IsEnabled(dir) {
		t.Fatal("missing switch read as enabled")
	}
	if err := os.WriteFile(filepath.Join(dir, SwitchFile), []byte("{bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if IsEnabled(dir) {
		t.Fatal("malformed switch read as enabled")
	}
	sw, err := SetEnabled(dir, true, time.Now())
	if err != nil || !sw.Enabled || !IsEnabled(dir) {
		t.Fatalf("SetEnabled(true) failed: %v %+v", err, sw)
	}
	if _, err := SetEnabled(dir, false, time.Now()); err != nil || IsEnabled(dir) {
		t.Fatalf("SetEnabled(false) failed: %v", err)
	}
}

func TestFramingRoundTripAndLimits(t *testing.T) {
	var buf bytes.Buffer
	payload := []byte(`{"type":"hello"}`)
	if err := WriteFrame(&buf, payload, MaxToExtensionBytes); err != nil {
		t.Fatal(err)
	}
	got, err := ReadFrame(&buf, MaxToExtensionBytes)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("round-trip mismatch: %q %v", got, err)
	}
	if err := WriteFrame(&buf, make([]byte, 16), 8); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("expected ErrFrameTooLarge, got %v", err)
	}
}

func TestInstallNativeHostAndUnpack(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, ".local", "share", "souls-house-companion")
	binPath := filepath.Join(home, ".local", "bin", "souls-house-companion")
	extDir, manifests, err := InstallNativeHost(home, stateDir, binPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(extDir, "manifest.json")); err != nil {
		t.Fatalf("unpacked manifest missing: %v", err)
	}
	if ExpectedExtensionVersion() == "" {
		t.Fatal("ExpectedExtensionVersion empty")
	}
	for _, mpath := range manifests {
		raw, err := os.ReadFile(mpath)
		if err != nil {
			t.Fatalf("read manifest %s: %v", mpath, err)
		}
		var m NativeHostManifest
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		want := []string{AllowedOrigin, "chrome-extension://kbefeccjdoigfffocalbjhfeenpgdonf/"}
		if m.Name != HostName || m.Path != binPath || m.Type != "stdio" || !slices.Equal(m.AllowedOrigins, want) {
			t.Fatalf("unexpected manifest: %+v", m)
		}
	}
}

func TestEmbeddedExtensionMetadataAndIcons(t *testing.T) {
	extFS := EmbeddedExtensionFS()
	raw, err := fs.ReadFile(extFS, "manifest.json")
	if err != nil {
		t.Fatalf("read embedded manifest.json: %v", err)
	}
	var m struct {
		Name        string            `json:"name"`
		Description string            `json:"description"`
		HomepageURL string            `json:"homepage_url"`
		Icons       map[string]string `json:"icons"`
		Action      struct {
			DefaultPopup string            `json:"default_popup"`
			DefaultTitle string            `json:"default_title"`
			DefaultIcon  map[string]string `json:"default_icon"`
		} `json:"action"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("parse embedded manifest.json: %v", err)
	}
	if m.Name != "souls.house Companion" {
		t.Fatalf("unexpected name: %q", m.Name)
	}
	if m.Description == "" || len(m.Description) > 132 {
		t.Fatalf("description missing or exceeds Chrome Web Store 132-char limit: len=%d %q", len(m.Description), m.Description)
	}
	if m.HomepageURL != "https://souls.house" {
		t.Fatalf("unexpected homepage_url: %q", m.HomepageURL)
	}
	if m.Action.DefaultTitle != "souls.house Companion" {
		t.Fatalf("unexpected action.default_title: %q", m.Action.DefaultTitle)
	}
	wantSizes := []int{16, 32, 48, 128}
	for _, sz := range wantSizes {
		key := strconv.Itoa(sz)
		for label, table := range map[string]map[string]string{"icons": m.Icons, "action.default_icon": m.Action.DefaultIcon} {
			rel, ok := table[key]
			if !ok || rel == "" {
				t.Fatalf("%s missing size %s", label, key)
			}
			pngBytes, err := fs.ReadFile(extFS, rel)
			if err != nil {
				t.Fatalf("%s[%s] (%s): %v", label, key, rel, err)
			}
			cfg, err := png.DecodeConfig(bytes.NewReader(pngBytes))
			if err != nil {
				t.Fatalf("%s[%s] (%s) invalid PNG: %v", label, key, rel, err)
			}
			if cfg.Width != sz || cfg.Height != sz {
				t.Fatalf("%s[%s] (%s): got %dx%d, want %dx%d", label, key, rel, cfg.Width, cfg.Height, sz, sz)
			}
		}
	}
}

func TestNormalizeExtensionVersion(t *testing.T) {
	valid := map[string]string{
		"v0.7.1":        "0.7.1",
		"0.7.1":         "0.7.1",
		"V1.2.3.4":      "1.2.3.4",
		"v0.7.1-rc.1":   "0.7.1",
		"v0.7.1+build1": "0.7.1",
		"0.1":           "0.1",
		"1":             "1",
	}
	for in, want := range valid {
		got, ok := NormalizeExtensionVersion(in)
		if !ok || got != want {
			t.Fatalf("NormalizeExtensionVersion(%q) = (%q, %v), want (%q, true)", in, got, ok, want)
		}
	}
	invalid := []string{
		"", "development", "dev-0365849", "03658490254a", "0.0.0", "v0",
		"v0.01.0", "v1.2.3.4.5", "v0.65536.0", "v1..2",
	}
	for _, in := range invalid {
		if got, ok := NormalizeExtensionVersion(in); ok {
			t.Fatalf("NormalizeExtensionVersion(%q) = (%q, true), want false", in, got)
		}
	}
}

func TestExtensionVersionFollowsCompanionVersion(t *testing.T) {
	t.Cleanup(func() { SetCompanionVersion("") })
	SetCompanionVersion("v0.7.1")
	if got := ExpectedExtensionVersion(); got != "0.7.1" {
		t.Fatalf("ExpectedExtensionVersion = %q, want 0.7.1", got)
	}

	stateDir := t.TempDir()
	// SyncUnpackedExtension is a no-op when chrome-extension has never been unpacked.
	if err := SyncUnpackedExtension(stateDir); err != nil {
		t.Fatalf("SyncUnpackedExtension on empty stateDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, ExtensionDir)); !os.IsNotExist(err) {
		t.Fatalf("SyncUnpackedExtension unexpectedly created %s", ExtensionDir)
	}

	// Seed an older v0.7.0-era unpacked manifest (0.1.0, no icons) and verify SyncUnpackedExtension refreshes it.
	extDir := filepath.Join(stateDir, ExtensionDir)
	if err := os.MkdirAll(extDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "manifest.json"), []byte(`{"manifest_version":3,"name":"souls.house Companion","version":"0.1.0"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := SyncUnpackedExtension(stateDir); err != nil {
		t.Fatalf("SyncUnpackedExtension refresh: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(extDir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m["version"] != "0.7.1" {
		t.Fatalf("unpacked manifest version = %v, want 0.7.1", m["version"])
	}
	if m["homepage_url"] != "https://souls.house" {
		t.Fatalf("unpacked manifest homepage_url = %v", m["homepage_url"])
	}
	if _, err := os.Stat(filepath.Join(extDir, "icons", "icon-128.png")); err != nil {
		t.Fatalf("unpacked icon-128.png missing: %v", err)
	}

	// Dev version falls back cleanly to embedded manifest version.
	SetCompanionVersion("dev-0365849")
	if got := ExpectedExtensionVersion(); got != "0.1.0" {
		t.Fatalf("dev ExpectedExtensionVersion = %q, want 0.1.0", got)
	}
}

func TestGrammarValidation(t *testing.T) {
	valid := []string{
		`{"command":"tabs"}`,
		`{"command":"open","url":"https://example.com"}`,
		`{"command":"click","tab_id":7,"ref":"e1","button":"right","count":2}`,
		`{"command":"scroll","tab_id":7,"delta_x":0,"delta_y":240}`,
		`{"command":"press","tab_id":7,"key":"Meta+a"}`,
		`{"command":"batch","steps":[{"command":"open","url":"https://example.com"},{"command":"read_page","mode":"interactive"},{"command":"close"}]}`,
	}
	for _, raw := range valid {
		if _, err := ParseRequest([]byte(raw)); err != nil {
			t.Fatalf("valid payload rejected (%s): %v", raw, err)
		}
	}
	invalid := []string{
		`{"command":"unknown"}`,
		`{"command":"read_page"}`, // missing tab_id outside batch
		`{"command":"open","url":"javascript:alert(1)"}`,
		`{"command":"click","tab_id":1,"ref":"e1","x":10,"y":20}`,
		`{"command":"click","tab_id":1,"ref":"e1","count":4}`,
		`{"command":"batch","steps":[{"command":"read_page"}]}`, // missing tab_id on step 1
		`{"command":"batch","steps":[{"command":"open","url":"https://example.com"},{"command":"close"},{"command":"read_page"}]}`, // closed tab
		`{"command":"tabs","bogus":1}`,
	}
	for _, raw := range invalid {
		if _, err := ParseRequest([]byte(raw)); err == nil {
			t.Fatalf("invalid payload accepted: %s", raw)
		}
	}
}

// fakeExt connects over a Unix socket or RunNativeHost pipes and speaks the extension wire protocol.
type fakeExt struct {
	conn net.Conn
	t    *testing.T
}

func dialFakeExt(t *testing.T, stateDir, profileID, extVersion string) (*fakeExt, map[string]any) {
	t.Helper()
	conn, err := net.Dial("unix", filepath.Join(stateDir, SocketFile))
	if err != nil {
		t.Fatalf("dial chrome.sock: %v", err)
	}
	hello, _ := json.Marshal(map[string]any{
		"type":              "hello",
		"protocol_version":  1,
		"extension_version": extVersion,
		"profile_id":        profileID,
	})
	if err := WriteFrame(conn, hello, MaxFromExtensionBytes); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	frame, err := ReadFrame(conn, MaxToExtensionBytes)
	if err != nil {
		t.Fatalf("read welcome: %v", err)
	}
	var welcome map[string]any
	if err := json.Unmarshal(frame, &welcome); err != nil {
		t.Fatalf("decode welcome: %v", err)
	}
	return &fakeExt{conn: conn, t: t}, welcome
}

func (f *fakeExt) readMsg() map[string]any {
	f.t.Helper()
	_ = f.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	raw, err := ReadFrame(f.conn, MaxToExtensionBytes)
	if err != nil {
		f.t.Fatalf("readMsg: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		f.t.Fatalf("unmarshal msg: %v", err)
	}
	return m
}

func (f *fakeExt) sendMsg(v any) {
	f.t.Helper()
	raw, _ := json.Marshal(v)
	if err := WriteFrame(f.conn, raw, MaxFromExtensionBytes); err != nil {
		f.t.Fatalf("sendMsg: %v", err)
	}
}

func TestBridgeEndToEndMultiProfileBatchScreenshotAndCancel(t *testing.T) {
	dir := socketDir(t)
	if _, err := SetEnabled(dir, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	b := &Bridge{StateDir: dir, ExpectedVersion: "0.1.0"}
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}

	// Check socket mode is 0600.
	info, err := os.Stat(filepath.Join(dir, SocketFile))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("chrome.sock perm = %v, err = %v", info.Mode().Perm(), err)
	}

	// Profile A connects first -> default_profile: true.
	extA, wA := dialFakeExt(t, dir, "p_alpha", "0.1.0")
	defer extA.conn.Close()
	if wA["type"] != "welcome" || wA["default_profile"] != true || wA["browser_enabled"] != true {
		t.Fatalf("unexpected welcome A: %+v", wA)
	}

	// Profile B connects second -> default_profile: false (does not hijack).
	// The Store may be ahead of the companion. Both must handle real calls.
	extB, wB := dialFakeExt(t, dir, "p_beta", "2.3.4")
	defer extB.conn.Close()
	if wB["default_profile"] != false {
		t.Fatalf("second profile hijacked default: %+v", wB)
	}

	// QueryStatus reports both profiles.
	st := QueryStatus(dir)
	if !st.Running || st.DefaultProfile != "p_alpha" || len(st.ConnectedProfiles) != 2 {
		t.Fatalf("unexpected status: %+v", st)
	}

	// Multi-profile tabs aggregates both profiles.
	go func() {
		mA := extA.readMsg()
		extA.sendMsg(map[string]any{
			"type": "result", "op_id": mA["op_id"], "step_id": mA["step_id"], "ok": true,
			"data": map[string]any{"tabs": []map[string]any{{"tab_id": 10, "title": "A"}}},
		})
		mB := extB.readMsg()
		extB.sendMsg(map[string]any{
			"type": "result", "op_id": mB["op_id"], "step_id": mB["step_id"], "ok": true,
			"data": map[string]any{"tabs": []map[string]any{{"tab_id": 20, "title": "B"}}},
		})
	}()
	out, format, err := b.Do(ctx, "op_tabs", "mira", "Mira", grantBrowser("mira"), []byte(`{"command":"tabs"}`))
	if err != nil || format != "json" {
		t.Fatalf("tabs failed: %v %s %s", err, format, out)
	}
	var tabsResp struct {
		OK   bool `json:"ok"`
		Data struct {
			Profiles []ProfileInfo    `json:"profiles"`
			Tabs     []map[string]any `json:"tabs"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &tabsResp); err != nil || !tabsResp.OK || len(tabsResp.Data.Profiles) != 2 || len(tabsResp.Data.Tabs) != 2 {
		t.Fatalf("unexpected tabs response: %s", out)
	}

	// Batch: open -> read_page (omitting tab_id) inherits tab_id=42 and profile_id=p_alpha.
	go func() {
		m1 := extA.readMsg()
		if m1["verb"] != "open" || m1["resident"] != "Mira" {
			t.Errorf("unexpected step 1: %+v", m1)
		}
		extA.sendMsg(map[string]any{
			"type": "result", "op_id": m1["op_id"], "step_id": m1["step_id"], "ok": true,
			"data": map[string]any{"profile_id": "p_alpha", "tab_id": 42, "url": "https://example.com"},
		})
		m2 := extA.readMsg()
		params := m2["params"].(map[string]any)
		if m2["verb"] != "read_page" || params["tab_id"] != float64(42) || params["profile_id"] != "p_alpha" {
			t.Errorf("step 2 did not inherit tab_id/profile_id: %+v", m2)
		}
		extA.sendMsg(map[string]any{
			"type": "result", "op_id": m2["op_id"], "step_id": m2["step_id"], "ok": true,
			"data": map[string]any{"title": "Example"},
		})
	}()
	batchIn := []byte(`{"command":"batch","steps":[{"command":"open","url":"https://example.com"},{"command":"read_page"}]}`)
	out, format, err = b.Do(ctx, "op_batch", "mira", "Mira", grantBrowser("mira"), batchIn)
	if err != nil || format != "json" {
		t.Fatalf("batch failed: %v %s %s", err, format, out)
	}

	// Single screenshot returns raw binary bytes.
	pngBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	go func() {
		m := extA.readMsg()
		extA.sendMsg(map[string]any{
			"type": "result", "op_id": m["op_id"], "step_id": m["step_id"], "ok": true,
			"binary_base64": base64.StdEncoding.EncodeToString(pngBytes),
			"mime":          "image/png", "width": 800, "height": 600,
		})
	}()
	out, format, err = b.Do(ctx, "op_shot", "mira", "Mira", grantBrowser("mira"), []byte(`{"command":"screenshot","tab_id":42}`))
	if err != nil || format != "binary" || !bytes.Equal(out, pngBytes) {
		t.Fatalf("screenshot failed: err=%v format=%s len=%d", err, format, len(out))
	}

	// Page refusal (js_dialog_open) comes back as JSON with err == nil.
	go func() {
		m := extA.readMsg()
		extA.sendMsg(map[string]any{
			"type": "result", "op_id": m["op_id"], "step_id": m["step_id"], "ok": false,
			"error": "js_dialog_open", "message": "Confirm dialog blocks tab",
			"open_dialog": map[string]any{"dialog_type": "confirm", "message": "Leave?"},
		})
	}()
	out, format, err = b.Do(ctx, "op_dlg", "mira", "Mira", grantBrowser("mira"), []byte(`{"command":"click","tab_id":42,"ref":"e1"}`))
	if err != nil || format != "json" || !bytes.Contains(out, []byte("js_dialog_open")) || !bytes.Contains(out, []byte("open_dialog")) {
		t.Fatalf("js_dialog_open failed: err=%v format=%s out=%s", err, format, out)
	}

	// Popup set_switch(false) aborts an in-flight op and broadcasts switch_state to both profiles.
	opDone := make(chan []byte, 1)
	go func() {
		res, _, _ := b.Do(ctx, "op_hang", "mira", "Mira", grantBrowser("mira"), []byte(`{"command":"eval","tab_id":42,"expression":"1+1"}`))
		opDone <- res
	}()
	_ = extA.readMsg() // receive call for op_hang
	extB.sendMsg(map[string]any{"type": "set_switch", "enabled": false})
	// extA should receive both cancel and switch_state (in either order).
	gotCancel, gotSwitchOff := false, false
	for i := 0; i < 2; i++ {
		m := extA.readMsg()
		if m["type"] == "cancel" && m["op_id"] == "op_hang" {
			gotCancel = true
		}
		if m["type"] == "switch_state" && m["browser_enabled"] == false {
			gotSwitchOff = true
		}
	}
	if !gotCancel || !gotSwitchOff {
		t.Fatalf("expected cancel=%v and switch_state(false)=%v", gotCancel, gotSwitchOff)
	}
	if IsEnabled(dir) {
		t.Fatal("browser-switch.json still enabled after set_switch(false)")
	}
	resHang := <-opDone
	if !bytes.Contains(resHang, []byte(`"outcome_unknown"`)) {
		t.Fatalf("expected outcome_unknown error for mid-flight mutating eval, got %s", resHang)
	}

	// Re-enable and verify mutating disconnect -> outcome_unknown.
	if _, err := SetEnabled(dir, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	NotifySwitchChange(dir)
	_ = extA.readMsg() // switch_state(true)
	go func() {
		_ = extA.readMsg()
		_ = extA.conn.Close() // drop mid-click
	}()
	out, format, err = b.Do(ctx, "op_drop", "mira", "Mira", grantBrowser("mira"), []byte(`{"command":"click","tab_id":42,"ref":"e1"}`))
	if err != nil || format != "json" || !bytes.Contains(out, []byte("outcome_unknown")) {
		t.Fatalf("expected outcome_unknown, got err=%v format=%s out=%s", err, format, out)
	}
}

func TestNativeHostRelay(t *testing.T) {
	dir := socketDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	b := &Bridge{StateDir: dir, ExpectedVersion: "0.1.0"}
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	hostErr := make(chan error, 1)
	go func() {
		hostErr <- RunNativeHost(ctx, AllowedOrigin, dir, inR, outW)
	}()

	hello, _ := json.Marshal(map[string]any{
		"type": "hello", "protocol_version": 1, "extension_version": "0.1.0", "profile_id": "p_relay",
	})
	if err := WriteFrame(inW, hello, MaxFromExtensionBytes); err != nil {
		t.Fatal(err)
	}
	welcomeRaw, err := ReadFrame(outR, MaxToExtensionBytes)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(welcomeRaw, []byte(`"welcome"`)) {
		t.Fatalf("expected welcome via native host, got %s", welcomeRaw)
	}
	_ = inW.Close()
	if err := <-hostErr; err != nil {
		t.Fatalf("native host returned error on clean EOF: %v", err)
	}
}

func TestBridgeQueuesConcurrentCallsPerProfile(t *testing.T) {
	dir := socketDir(t)
	if _, err := SetEnabled(dir, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	b := &Bridge{StateDir: dir, ExpectedVersion: "0.1.0"}
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}

	ext, _ := dialFakeExt(t, dir, "p_shared", "0.1.0")
	defer ext.conn.Close()

	var inFlight atomic.Int32
	var sawOverlap atomic.Bool
	go func() {
		for i := 0; i < 2; i++ {
			m := ext.readMsg()
			if inFlight.Add(1) > 1 {
				sawOverlap.Store(true)
			}
			time.Sleep(80 * time.Millisecond)
			inFlight.Add(-1)
			ext.sendMsg(map[string]any{
				"type":    "result",
				"op_id":   m["op_id"],
				"step_id": m["step_id"],
				"ok":      true,
				"data":    map[string]any{"resident": m["resident"]},
			})
		}
	}()

	pol := policy.Policy{Residents: []policy.Resident{
		{ID: "mira", Browser: true},
		{ID: "reed", Browser: true},
	}}
	var wg sync.WaitGroup
	results := make([][]byte, 2)
	errs := make([]error, 2)
	for i, res := range []struct{ id, name string }{{"mira", "Mira"}, {"reed", "Reed"}} {
		wg.Add(1)
		go func(idx int, id, name string) {
			defer wg.Done()
			out, _, err := b.Do(ctx, "op_q_"+id, id, name, pol, []byte(`{"command":"tabs","profile_id":"p_shared"}`))
			results[idx] = out
			errs[idx] = err
		}(i, res.id, res.name)
	}
	wg.Wait()
	if sawOverlap.Load() {
		t.Fatal("extension saw overlapping calls on the same profile")
	}
	for i := range results {
		if errs[i] != nil || !bytes.Contains(results[i], []byte(`"ok":true`)) {
			t.Fatalf("call %d failed: err=%v out=%s", i, errs[i], results[i])
		}
	}
}

func TestBatchUpfrontCloseScopeAndAlignedLimits(t *testing.T) {
	// Explicit close of the carried-over tab clears scope upfront.
	if _, err := ParseRequest([]byte(`{"command":"batch","steps":[{"command":"click","tab_id":5,"ref":"e1"},{"command":"close","tab_id":5},{"command":"read_page"}]}`)); err == nil {
		t.Fatal("expected ErrInvalid when read_page follows close of the same tab_id")
	}
	// Explicit close alone does not put that closed tab in scope.
	if _, err := ParseRequest([]byte(`{"command":"batch","steps":[{"command":"close","tab_id":5},{"command":"read_page"}]}`)); err == nil {
		t.Fatal("expected ErrInvalid when read_page follows standalone close")
	}
	// Closing a different tab keeps the carried-over tab in scope.
	if _, err := ParseRequest([]byte(`{"command":"batch","steps":[{"command":"click","tab_id":5,"ref":"e1"},{"command":"close","tab_id":6},{"command":"read_page"}]}`)); err != nil {
		t.Fatalf("expected valid batch when closing a different tab_id, got %v", err)
	}
	// Explicit profile_id without tab_id on a tab-dependent step is rejected upfront.
	if _, err := ParseRequest([]byte(`{"command":"batch","steps":[{"command":"open","url":"https://example.com","profile_id":"p_a"},{"command":"close","profile_id":"p_b"}]}`)); err == nil {
		t.Fatal("expected ErrInvalid when tab-dependent step sets profile_id without tab_id")
	}
	// Aligned extension limits: console/network <= 200, no about:blank.
	if _, err := ParseRequest([]byte(`{"command":"console","tab_id":1,"limit":200}`)); err != nil {
		t.Fatalf("expected limit 200 valid, got %v", err)
	}
	if _, err := ParseRequest([]byte(`{"command":"console","tab_id":1,"limit":201}`)); err == nil {
		t.Fatal("expected limit 201 rejected")
	}
	if _, err := ParseRequest([]byte(`{"command":"open","url":"about:blank"}`)); err == nil {
		t.Fatal("expected about:blank rejected")
	}
}

func TestBatchTwoProfileCarryOver(t *testing.T) {
	dir := socketDir(t)
	if _, err := SetEnabled(dir, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	b := &Bridge{StateDir: dir, ExpectedVersion: "0.1.0"}
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ext1, _ := dialFakeExt(t, dir, "p_one", "0.1.0")
	defer ext1.conn.Close()
	ext2, _ := dialFakeExt(t, dir, "p_two", "0.1.0")
	defer ext2.conn.Close()

	// Step 1: open on p_two. Step 2: click tab 7 on default (p_one). Step 3: read_page {} MUST go to p_one!
	go func() {
		m1 := ext2.readMsg()
		if m1["verb"] != "open" {
			t.Errorf("ext2 expected open, got %v", m1["verb"])
		}
		ext2.sendMsg(map[string]any{"type": "result", "op_id": m1["op_id"], "step_id": m1["step_id"], "ok": true, "data": map[string]any{"profile_id": "p_two", "tab_id": 99}})

		m2 := ext1.readMsg()
		if m2["verb"] != "click" {
			t.Errorf("ext1 expected click, got %v", m2["verb"])
		}
		ext1.sendMsg(map[string]any{"type": "result", "op_id": m2["op_id"], "step_id": m2["step_id"], "ok": true, "data": map[string]any{"ok": true}})

		m3 := ext1.readMsg()
		if m3["verb"] != "read_page" {
			t.Errorf("ext1 expected read_page on default profile, got %v", m3["verb"])
		}
		ext1.sendMsg(map[string]any{"type": "result", "op_id": m3["op_id"], "step_id": m3["step_id"], "ok": true, "data": map[string]any{"title": "DefaultTab7"}})
	}()

	batch := `{"command":"batch","steps":[{"command":"open","url":"https://example.com","profile_id":"p_two"},{"command":"click","tab_id":7,"ref":"e1"},{"command":"read_page"}]}`
	out, _, err := b.Do(ctx, "op_2p", "mira", "Mira", grantBrowser("mira"), []byte(batch))
	if err != nil || !bytes.Contains(out, []byte(`"DefaultTab7"`)) {
		t.Fatalf("expected DefaultTab7 from p_one, got err=%v out=%s", err, out)
	}
}

func TestWrongProtocolNeverRegisters(t *testing.T) {
	b := &Bridge{StateDir: socketDir(t)}
	if err := b.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, protocol := range []int{0, 2} {
		conn, err := net.Dial("unix", filepath.Join(b.StateDir, SocketFile))
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		f := fakeExt{conn: conn, t: t}
		f.sendMsg(map[string]any{"type": "hello", "protocol_version": protocol,
			"extension_version": b.expectedVersion(), "profile_id": "wrong"})
		_, err = ReadFrame(conn, MaxToExtensionBytes)
		conn.Close()
		if !errors.Is(err, io.EOF) || len(b.StatusSnapshot().ConnectedProfiles) != 0 {
			t.Fatalf("protocol %d: want rejection before welcome, got %v", protocol, err)
		}
	}
}

func TestOlderReleaseAndResultTooLargeAndSwitchBroadcastOnConnect(t *testing.T) {
	dir := socketDir(t)
	if _, err := SetEnabled(dir, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	b := &Bridge{StateDir: dir, ExpectedVersion: "0.2.0"}
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}
	stale, welcome := dialFakeExt(t, dir, "p_stale", "0.1.0")
	defer stale.conn.Close()
	if welcome["expected_extension_version"] != "0.2.0" {
		t.Fatalf("missing unpacked update hint: %v", welcome)
	}
	go func() {
		call := stale.readMsg()
		stale.sendMsg(map[string]any{"type": "result", "op_id": call["op_id"], "step_id": call["step_id"],
			"ok": true, "data": map[string]any{"tabs": []map[string]any{{"tab_id": 1, "title": "Older"}}}})
	}()
	out, _, err := b.Do(ctx, "op_stale", "mira", "Mira", grantBrowser("mira"), []byte(`{"command":"tabs","profile_id":"p_stale"}`))
	if err != nil || !bytes.Contains(out, []byte(`"Older"`)) {
		t.Fatalf("older compatible release failed, got err=%v out=%s", err, out)
	}

	// Test switch-off on disk just before a second profile connects still broadcasts to first profile.
	if _, err := SetEnabled(dir, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	second, _ := dialFakeExt(t, dir, "p_fresh", "0.2.0")
	defer second.conn.Close()
	// stale should receive switch_state(false) via syncSwitchFromDisk triggered by second connecting.
	msg := stale.readMsg()
	if msg["type"] != "switch_state" || msg["browser_enabled"] != false {
		t.Fatalf("expected switch_state(false) broadcast to first profile, got %#v", msg)
	}

	// Test encodeBatchJSON size guard strips step data while keeping step list.
	huge := json.RawMessage(`"` + strings.Repeat("x", maxJSONResultBytes+1024) + `"`)
	steps := []batchStepResult{{Step: 1, Command: "read_page", OK: true, Data: huge}}
	encoded, format, encErr := encodeBatchJSON(jsonEnvelope{OK: true, Data: batchData{Steps: steps}}, steps, 0)
	if encErr != nil || format != "json" || len(encoded) > maxJSONResultBytes || !bytes.Contains(encoded, []byte(`"result_too_large"`)) || !bytes.Contains(encoded, []byte(`"read_page"`)) {
		t.Fatalf("expected result_too_large with step list kept, got err=%v len=%d out=%s", encErr, len(encoded), encoded)
	}
}
