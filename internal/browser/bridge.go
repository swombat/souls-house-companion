package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/swombat/souls-house-companion/internal/policy"
)

const (
	maxBinaryResultBytes = 8 << 20
	maxJSONResultBytes   = 8 << 20
	maxBatchInlineBytes  = 6 << 20
	resultPostHeadroom   = 2 * time.Second
	cancelSettleTimeout  = 250 * time.Millisecond
)

// ProfileInfo describes a connected Chrome profile.
type ProfileInfo struct {
	ProfileID        string `json:"profile_id"`
	Default          bool   `json:"default"`
	ExtensionVersion string `json:"extension_version,omitempty"`
}

// BridgeStatus is returned by local status queries over chrome.sock.
type BridgeStatus struct {
	Running           bool          `json:"running"`
	DefaultProfile    string        `json:"default_profile,omitempty"`
	ConnectedProfiles []ProfileInfo `json:"connected_profiles"`
}

type callKey struct {
	opID   string
	stepID int
}

type extResult struct {
	Type         string          `json:"type"`
	OpID         string          `json:"op_id"`
	StepID       int             `json:"step_id"`
	OK           bool            `json:"ok"`
	Data         json.RawMessage `json:"data,omitempty"`
	BinaryBase64 string          `json:"binary_base64,omitempty"`
	Mime         string          `json:"mime,omitempty"`
	Width        int             `json:"width,omitempty"`
	Height       int             `json:"height,omitempty"`
	Error        string          `json:"error,omitempty"`
	Message      string          `json:"message,omitempty"`
	OpenDialog   json.RawMessage `json:"open_dialog,omitempty"`
}

type profileConn struct {
	profileID        string
	extensionVersion string
	conn             net.Conn
	connectedAt      time.Time

	writeMu sync.Mutex
	// callSlot serializes calls to a single Chrome profile so concurrent
	// residents queue cleanly instead of colliding with extension "busy".
	callSlot chan struct{}
	closedCh chan struct{}

	pendingMu sync.Mutex
	pending   map[callKey]chan extResult
	closed    bool
}

func (p *profileConn) send(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_ = p.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return WriteFrame(p.conn, data, MaxToExtensionBytes)
}

func (p *profileConn) registerPending(key callKey) (chan extResult, bool) {
	p.pendingMu.Lock()
	defer p.pendingMu.Unlock()
	if p.closed {
		return nil, false
	}
	ch := make(chan extResult, 1)
	p.pending[key] = ch
	return ch, true
}

func (p *profileConn) unregisterPending(key callKey) {
	p.pendingMu.Lock()
	delete(p.pending, key)
	p.pendingMu.Unlock()
}

func (p *profileConn) deliver(res extResult) {
	key := callKey{opID: res.OpID, stepID: res.StepID}
	p.pendingMu.Lock()
	ch, ok := p.pending[key]
	if ok {
		delete(p.pending, key)
	}
	p.pendingMu.Unlock()
	if ok {
		ch <- res
	}
}

func (p *profileConn) closeAll() {
	p.pendingMu.Lock()
	if p.closed {
		p.pendingMu.Unlock()
		return
	}
	p.closed = true
	if p.closedCh != nil {
		close(p.closedCh)
	}
	for k, ch := range p.pending {
		delete(p.pending, k)
		close(ch)
	}
	p.pendingMu.Unlock()
	_ = p.conn.Close()
}

// Bridge runs the companion daemon's chrome.sock Unix socket server, tracks
// connected Chrome profiles, synchronises browser-switch.json, and executes
// browser operations and batches.
type Bridge struct {
	StateDir        string
	Paused          func() error
	ExpectedVersion string

	mu             sync.Mutex
	profiles       map[string]*profileConn
	defaultProfile string
	lastSwitch     bool
	switchKnown    bool
	activeOps      map[string]context.CancelFunc
}

func (b *Bridge) init() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.profiles == nil {
		b.profiles = map[string]*profileConn{}
	}
	if b.activeOps == nil {
		b.activeOps = map[string]context.CancelFunc{}
	}
	if !b.switchKnown {
		b.lastSwitch = IsEnabled(b.StateDir)
		b.switchKnown = true
	}
}

func (b *Bridge) expectedVersion() string {
	if b.ExpectedVersion != "" {
		return b.ExpectedVersion
	}
	return ExpectedExtensionVersion()
}

// SwitchEnabled reports whether browser-switch.json is currently enabled.
func (b *Bridge) SwitchEnabled() bool {
	return IsEnabled(b.StateDir)
}

// Ready returns nil when the local switch is enabled and the companion is not paused.
func (b *Bridge) Ready() error {
	if !b.SwitchEnabled() {
		return ErrDenied
	}
	if b.Paused != nil && b.Paused() != nil {
		return ErrDenied
	}
	return nil
}

// StatusSnapshot returns a snapshot of connected profiles and the bound default profile.
func (b *Bridge) StatusSnapshot() BridgeStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := BridgeStatus{
		Running:           true,
		DefaultProfile:    b.defaultProfile,
		ConnectedProfiles: make([]ProfileInfo, 0, len(b.profiles)),
	}
	for _, p := range b.profiles {
		out.ConnectedProfiles = append(out.ConnectedProfiles, ProfileInfo{
			ProfileID:        p.profileID,
			Default:          p.profileID == b.defaultProfile,
			ExtensionVersion: p.extensionVersion,
		})
	}
	sort.Slice(out.ConnectedProfiles, func(i, j int) bool {
		if out.ConnectedProfiles[i].Default != out.ConnectedProfiles[j].Default {
			return out.ConnectedProfiles[i].Default
		}
		return out.ConnectedProfiles[i].ProfileID < out.ConnectedProfiles[j].ProfileID
	})
	return out
}

func (b *Bridge) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	frame, err := ReadFrame(conn, MaxFromExtensionBytes)
	if err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	var envelope struct {
		Type             string `json:"type"`
		ProtocolVersion  int    `json:"protocol_version"`
		ExtensionVersion string `json:"extension_version"`
		ProfileID        string `json:"profile_id"`
	}
	if json.Unmarshal(frame, &envelope) != nil {
		return
	}

	switch envelope.Type {
	case "switch_notify":
		b.syncSwitchFromDisk()
		return
	case "status_query":
		data, err := json.Marshal(b.StatusSnapshot())
		if err == nil {
			_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
			_ = WriteFrame(conn, data, MaxToExtensionBytes)
		}
		return
	case "hello":
		if envelope.ProtocolVersion != 1 || envelope.ProfileID == "" || len(envelope.ProfileID) > 128 {
			return
		}
	default:
		return
	}

	pc := &profileConn{
		profileID:        envelope.ProfileID,
		extensionVersion: envelope.ExtensionVersion,
		conn:             conn,
		connectedAt:      time.Now(),
		callSlot:         make(chan struct{}, 1),
		closedCh:         make(chan struct{}),
		pending:          map[callKey]chan extResult{},
	}

	b.mu.Lock()
	var replaced *profileConn
	if prev, ok := b.profiles[pc.profileID]; ok {
		replaced = prev
	}
	b.profiles[pc.profileID] = pc
	if b.defaultProfile == "" {
		b.defaultProfile = pc.profileID
	}
	isDefault := b.defaultProfile == pc.profileID
	enabled := IsEnabled(b.StateDir)
	b.mu.Unlock()

	if replaced != nil {
		replaced.closeAll()
	}

	defer func() {
		b.removeProfile(pc)
		pc.closeAll()
	}()

	welcome := map[string]any{
		"type":                       "welcome",
		"protocol_version":           1,
		"expected_extension_version": b.expectedVersion(),
		"browser_enabled":            enabled,
		"default_profile":            isDefault,
	}
	if err := pc.send(welcome); err != nil {
		return
	}
	// Reconcile disk switch state without suppressing broadcasts if the switch
	// changed just before this profile connected.
	b.syncSwitchFromDisk()

	// Read frames until disconnect or ctx cancellation.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			pc.closeAll()
		case <-done:
		}
	}()

	for {
		f, err := ReadFrame(conn, MaxFromExtensionBytes)
		if err != nil {
			return
		}
		var hdr struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(f, &hdr) != nil {
			continue
		}
		switch hdr.Type {
		case "result":
			var res extResult
			if json.Unmarshal(f, &res) == nil {
				pc.deliver(res)
			}
		case "set_switch":
			var msg struct {
				Enabled *bool `json:"enabled"`
			}
			if json.Unmarshal(f, &msg) == nil && msg.Enabled != nil {
				if _, err := SetEnabled(b.StateDir, *msg.Enabled, time.Now()); err == nil {
					b.applySwitchState(*msg.Enabled, true)
				}
			}
		}
	}
}

func (b *Bridge) removeProfile(pc *profileConn) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cur, ok := b.profiles[pc.profileID]
	if !ok || cur != pc {
		return
	}
	delete(b.profiles, pc.profileID)
	if b.defaultProfile == pc.profileID {
		b.defaultProfile = ""
		// Promote the earliest-connected remaining profile if any.
		var oldest *profileConn
		for _, cand := range b.profiles {
			if oldest == nil || cand.connectedAt.Before(oldest.connectedAt) {
				oldest = cand
			}
		}
		if oldest != nil {
			b.defaultProfile = oldest.profileID
		}
	}
}

func (b *Bridge) syncSwitchFromDisk() {
	enabled := IsEnabled(b.StateDir)
	b.applySwitchState(enabled, false)
}

func (b *Bridge) applySwitchState(enabled bool, forceBroadcast bool) {
	b.mu.Lock()
	changed := !b.switchKnown || b.lastSwitch != enabled
	b.lastSwitch = enabled
	b.switchKnown = true
	if !changed && !forceBroadcast {
		b.mu.Unlock()
		return
	}
	conns := make([]*profileConn, 0, len(b.profiles))
	for _, p := range b.profiles {
		conns = append(conns, p)
	}
	var cancels []context.CancelFunc
	if !enabled {
		for _, c := range b.activeOps {
			cancels = append(cancels, c)
		}
	}
	b.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	msg := map[string]any{
		"type":            "switch_state",
		"browser_enabled": enabled,
	}
	for _, p := range conns {
		_ = p.send(msg)
	}
}

func (b *Bridge) watchSwitch(ctx context.Context) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.syncSwitchFromDisk()
		}
	}
}

func (b *Bridge) closeAllProfiles() {
	b.mu.Lock()
	conns := make([]*profileConn, 0, len(b.profiles))
	for _, p := range b.profiles {
		conns = append(conns, p)
	}
	b.profiles = map[string]*profileConn{}
	b.defaultProfile = ""
	cancels := make([]context.CancelFunc, 0, len(b.activeOps))
	for _, c := range b.activeOps {
		cancels = append(cancels, c)
	}
	b.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	for _, p := range conns {
		p.closeAll()
	}
}

func (b *Bridge) resolveProfile(requested string) (*profileConn, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.profiles) == 0 {
		return nil, "chrome_not_connected"
	}
	if requested != "" {
		if p, ok := b.profiles[requested]; ok {
			return p, ""
		}
		return nil, "profile_not_found"
	}
	if p, ok := b.profiles[b.defaultProfile]; ok {
		return p, ""
	}
	return nil, "chrome_not_connected"
}

func (b *Bridge) allProfiles() ([]*profileConn, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]*profileConn, 0, len(b.profiles))
	for _, p := range b.profiles {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].profileID == b.defaultProfile {
			return true
		}
		if out[j].profileID == b.defaultProfile {
			return false
		}
		return out[i].profileID < out[j].profileID
	})
	return out, b.defaultProfile
}

func (b *Bridge) registerOp(opID string, cancel context.CancelFunc) {
	b.mu.Lock()
	if b.activeOps == nil {
		b.activeOps = map[string]context.CancelFunc{}
	}
	b.activeOps[opID] = cancel
	b.mu.Unlock()
}

func (b *Bridge) unregisterOp(opID string) {
	b.mu.Lock()
	delete(b.activeOps, opID)
	b.mu.Unlock()
}

type jsonEnvelope struct {
	OK         bool            `json:"ok"`
	Data       any             `json:"data,omitempty"`
	Error      string          `json:"error,omitempty"`
	Message    string          `json:"message,omitempty"`
	OpenDialog json.RawMessage `json:"open_dialog,omitempty"`
}

type batchStepResult struct {
	Step                 int             `json:"step"`
	Command              string          `json:"command"`
	OK                   bool            `json:"ok"`
	Data                 any             `json:"data,omitempty"`
	BinaryBase64         string          `json:"binary_base64,omitempty"`
	BinaryOmittedInBatch bool            `json:"binary_omitted_in_batch,omitempty"`
	Mime                 string          `json:"mime,omitempty"`
	Width                int             `json:"width,omitempty"`
	Height               int             `json:"height,omitempty"`
	Error                string          `json:"error,omitempty"`
	Message              string          `json:"message,omitempty"`
	OpenDialog           json.RawMessage `json:"open_dialog,omitempty"`
}

type batchData struct {
	Steps      []batchStepResult `json:"steps"`
	FailedStep int               `json:"failed_step,omitempty"`
}

// Do authorizes, validates and executes a single or batched browser operation.
// Returns (payload, format, err) where err is ErrDenied or ErrInvalid for
// X-Companion-Error refusals, and nil for normal JSON or binary results
// (including page/bridge refusals such as js_dialog_open, chrome_not_connected
// and outcome_unknown).
func (b *Bridge) Do(ctx context.Context, opID, residentID, residentName string, remotePolicy policy.Policy, rawInput []byte) ([]byte, string, error) {
	if !policy.RemoteAllowsBrowser(remotePolicy, residentID) || b.Ready() != nil {
		return nil, "json", ErrDenied
	}
	req, err := ParseRequest(rawInput)
	if err != nil {
		return nil, "json", ErrInvalid
	}

	opCtx, cancel := stepContext(ctx, req.TimeoutSeconds)
	defer cancel()
	b.registerOp(opID, cancel)
	defer b.unregisterOp(opID)

	residentLabel := residentName
	if residentLabel == "" {
		residentLabel = residentID
	}

	if !req.IsBatch {
		res, _ := b.execStep(opCtx, opID, 1, residentLabel, req.Steps[0], req.Steps[0].Params)
		if req.Steps[0].Command == "screenshot" && res.OK {
			decoded, decErr := base64.StdEncoding.DecodeString(res.BinaryBase64)
			if decErr != nil || len(decoded) == 0 || len(decoded) > maxBinaryResultBytes {
				return encodeJSON(jsonEnvelope{
					OK:      false,
					Error:   "invalid_screenshot",
					Message: "Screenshot payload was unreadable or exceeded 8 MiB",
				})
			}
			return decoded, "binary", nil
		}
		if !res.OK {
			return encodeJSON(jsonEnvelope{
				OK:         false,
				Error:      res.Error,
				Message:    res.Message,
				OpenDialog: res.OpenDialog,
			})
		}
		var data any
		if len(res.Data) > 0 {
			data = res.Data
		}
		return encodeJSON(jsonEnvelope{OK: true, Data: data})
	}

	// Batch execution: re-check the request policy snapshot, live local switch,
	// pause state, and deadline before every step. (Live house grant revocation
	// closes the companion websocket and cancels ctx.)
	var (
		lastProfileID string
		lastTabID     int
		hasLastTab    bool
		inlineBudget  = maxBatchInlineBytes
		stepResults   = make([]batchStepResult, 0, len(req.Steps))
	)
	for i, step := range req.Steps {
		stepID := i + 1
		if !policy.RemoteAllowsBrowser(remotePolicy, residentID) || b.Ready() != nil {
			if i == 0 {
				return nil, "json", ErrDenied
			}
			return encodeBatchJSON(jsonEnvelope{
				OK:      false,
				Error:   "stopped",
				Message: "Browser control was disabled before step",
				Data:    batchData{Steps: stepResults, FailedStep: stepID},
			}, stepResults, stepID)
		}
		if err := opCtx.Err(); err != nil {
			code := "cancelled"
			if errors.Is(err, context.DeadlineExceeded) {
				code = "timeout"
			}
			return encodeBatchJSON(jsonEnvelope{
				OK:      false,
				Error:   code,
				Message: "Operation deadline or cancellation reached before step",
				Data:    batchData{Steps: stepResults, FailedStep: stepID},
			}, stepResults, stepID)
		}

		params := cloneParams(step.Params)
		effectiveProfile := step.ProfileID
		effectiveTab := step.TabID
		if step.RequiresTab && !step.HasTabID {
			if !hasLastTab {
				if i == 0 {
					return nil, "json", ErrInvalid
				}
				return encodeBatchJSON(jsonEnvelope{
					OK:      false,
					Error:   "invalid",
					Message: "No tab in scope for batch step",
					Data:    batchData{Steps: stepResults, FailedStep: stepID},
				}, stepResults, stepID)
			}
			effectiveTab = lastTabID
			params["tab_id"] = lastTabID
			if effectiveProfile == "" && lastProfileID != "" {
				effectiveProfile = lastProfileID
				params["profile_id"] = lastProfileID
			}
		}
		stepForExec := step
		stepForExec.ProfileID = effectiveProfile
		stepForExec.TabID = effectiveTab
		if step.RequiresTab {
			stepForExec.HasTabID = true
		}

		res, usedProfile := b.execStep(opCtx, opID, stepID, residentLabel, stepForExec, params)
		sr := batchStepResult{
			Step:       stepID,
			Command:    step.Command,
			OK:         res.OK,
			Error:      res.Error,
			Message:    res.Message,
			OpenDialog: res.OpenDialog,
		}
		if res.OK {
			if step.Command == "screenshot" {
				sr.Mime = res.Mime
				sr.Width = res.Width
				sr.Height = res.Height
				if len(res.BinaryBase64) > 0 && len(res.BinaryBase64) <= inlineBudget {
					sr.BinaryBase64 = res.BinaryBase64
					inlineBudget -= len(res.BinaryBase64)
				} else if len(res.BinaryBase64) > 0 {
					sr.BinaryOmittedInBatch = true
				}
			} else if len(res.Data) > 0 {
				sr.Data = res.Data
			}
		}
		stepResults = append(stepResults, sr)
		if !res.OK {
			return encodeBatchJSON(jsonEnvelope{
				OK:         false,
				Error:      res.Error,
				Message:    res.Message,
				OpenDialog: res.OpenDialog,
				Data:       batchData{Steps: stepResults, FailedStep: stepID},
			}, stepResults, stepID)
		}

		// Update carried-over (profile_id, tab_id) for subsequent batch steps.
		switch step.Command {
		case "open":
			var opened struct {
				ProfileID string `json:"profile_id"`
				TabID     int    `json:"tab_id"`
			}
			if json.Unmarshal(res.Data, &opened) == nil && opened.TabID > 0 {
				lastTabID = opened.TabID
				hasLastTab = true
				if opened.ProfileID != "" {
					lastProfileID = opened.ProfileID
				} else if usedProfile != "" {
					lastProfileID = usedProfile
				} else if effectiveProfile != "" {
					lastProfileID = effectiveProfile
				} else {
					lastProfileID = ""
				}
			}
		case "close":
			if hasLastTab && effectiveTab == lastTabID && (usedProfile == "" || lastProfileID == "" || usedProfile == lastProfileID) {
				hasLastTab = false
				lastTabID = 0
				lastProfileID = ""
			}
		default:
			if step.HasTabID {
				lastTabID = step.TabID
				hasLastTab = true
				if usedProfile != "" {
					lastProfileID = usedProfile
				} else {
					lastProfileID = step.ProfileID
				}
			}
		}
	}

	return encodeBatchJSON(jsonEnvelope{OK: true, Data: batchData{Steps: stepResults}}, stepResults, 0)
}

func stepContext(ctx context.Context, timeoutSeconds int) (context.Context, context.CancelFunc) {
	now := time.Now()
	reqDur := time.Duration(timeoutSeconds) * time.Second
	target := now.Add(reqDur)
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl)
		margin := resultPostHeadroom
		if rem <= 4*time.Second {
			margin = rem / 4
		}
		safe := dl.Add(-margin)
		if safe.Before(target) {
			target = safe
		}
	} else {
		margin := resultPostHeadroom
		if reqDur <= 4*time.Second {
			margin = reqDur / 4
		}
		target = now.Add(reqDur - margin)
	}
	return context.WithDeadline(ctx, target)
}

func (b *Bridge) execStep(ctx context.Context, opID string, stepID int, resident string, step Step, params map[string]any) (extResult, string) {
	if step.Command == "tabs" && step.ProfileID == "" {
		return b.execTabsAllProfiles(ctx, opID, stepID, resident), ""
	}
	pc, errCode := b.resolveProfile(step.ProfileID)
	if pc == nil {
		msg := "Chrome extension is not connected"
		if errCode == "profile_not_found" {
			msg = "Requested Chrome profile is not connected"
		}
		return extResult{OK: false, Error: errCode, Message: msg}, ""
	}
	return b.callProfile(ctx, pc, opID, stepID, resident, step, params), pc.profileID
}

func (b *Bridge) execTabsAllProfiles(ctx context.Context, opID string, stepID int, resident string) extResult {
	profiles, defaultID := b.allProfiles()
	if len(profiles) == 0 {
		return extResult{OK: false, Error: "chrome_not_connected", Message: "Chrome extension is not connected"}
	}
	profileInfos := make([]ProfileInfo, 0, len(profiles))
	allTabs := make([]map[string]any, 0)
	for _, p := range profiles {
		profileInfos = append(profileInfos, ProfileInfo{
			ProfileID:        p.profileID,
			Default:          p.profileID == defaultID,
			ExtensionVersion: p.extensionVersion,
		})
		res := b.callProfile(ctx, p, opID, stepID, resident, Step{Command: "tabs"}, map[string]any{})
		if !res.OK {
			if len(profiles) == 1 {
				return res
			}
			continue
		}
		var payload struct {
			Tabs []map[string]any `json:"tabs"`
		}
		if json.Unmarshal(res.Data, &payload) == nil {
			for _, tab := range payload.Tabs {
				tab["profile_id"] = p.profileID
				allTabs = append(allTabs, tab)
			}
		}
	}
	raw, err := json.Marshal(map[string]any{
		"profiles": profileInfos,
		"tabs":     allTabs,
	})
	if err != nil {
		return extResult{OK: false, Error: "internal_error", Message: "Could not encode tabs"}
	}
	return extResult{OK: true, Data: raw}
}

func (b *Bridge) callProfile(ctx context.Context, pc *profileConn, opID string, stepID int, resident string, step Step, params map[string]any) extResult {
	if expected := b.expectedVersion(); expected != "" && pc.extensionVersion != expected {
		return extResult{
			OK:      false,
			Error:   "extension_reload_required",
			Message: "Chrome extension version does not match companion; reload the extension in chrome://extensions",
		}
	}

	select {
	case pc.callSlot <- struct{}{}:
		defer func() { <-pc.callSlot }()
	case <-pc.closedCh:
		return extResult{OK: false, Error: "chrome_not_connected", Message: "Chrome extension disconnected"}
	case <-ctx.Done():
		if !b.SwitchEnabled() {
			return extResult{OK: false, Error: "stopped", Message: "Browser control turned off"}
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return extResult{OK: false, Error: "timeout", Message: "Browser step timed out while queued"}
		}
		return extResult{OK: false, Error: "cancelled", Message: "Browser step cancelled while queued"}
	}

	key := callKey{opID: opID, stepID: stepID}
	ch, ok := pc.registerPending(key)
	if !ok {
		return extResult{OK: false, Error: "chrome_not_connected", Message: "Chrome extension disconnected"}
	}
	defer pc.unregisterPending(key)

	deadline, hasDeadline := ctx.Deadline()
	if !hasDeadline {
		deadline = time.Now().Add(30 * time.Second)
	}
	callMsg := map[string]any{
		"type":        "call",
		"op_id":       opID,
		"step_id":     stepID,
		"deadline_ms": deadline.UnixMilli(),
		"resident":    resident,
		"verb":        step.Command,
		"params":      params,
	}
	if err := pc.send(callMsg); err != nil {
		return disconnectResult(step.Mutating)
	}

	select {
	case res, ok := <-ch:
		if !ok {
			return disconnectResult(step.Mutating)
		}
		return res
	case <-ctx.Done():
		_ = pc.send(map[string]any{
			"type":    "cancel",
			"op_id":   opID,
			"step_id": stepID,
		})
		// Give the extension a brief window to unwind the cancelled call before
		// releasing callSlot so the next queued caller doesn't hit "busy".
		settle := time.NewTimer(cancelSettleTimeout)
		select {
		case <-ch:
		case <-pc.closedCh:
		case <-settle.C:
		}
		settle.Stop()
		if step.Mutating {
			msg := "Browser mutating step cancelled after dispatch; state may have changed"
			if !b.SwitchEnabled() {
				msg = "Browser control turned off during mutating step; state may have changed"
			} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				msg = "Browser mutating step timed out after dispatch; state may have changed"
			}
			return extResult{OK: false, Error: "outcome_unknown", Message: msg}
		}
		if !b.SwitchEnabled() {
			return extResult{OK: false, Error: "stopped", Message: "Browser control turned off"}
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return extResult{OK: false, Error: "timeout", Message: "Browser step timed out"}
		}
		return extResult{OK: false, Error: "cancelled", Message: "Browser step cancelled"}
	}
}

func disconnectResult(mutating bool) extResult {
	if mutating {
		return extResult{
			OK:      false,
			Error:   "outcome_unknown",
			Message: "Chrome disconnected during a mutating step; state may have changed",
		}
	}
	return extResult{
		OK:      false,
		Error:   "chrome_disconnected",
		Message: "Chrome disconnected during step",
	}
}

func cloneParams(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src)+2)
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func encodeJSON(v any) ([]byte, string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, "json", err
	}
	if len(data) > maxJSONResultBytes {
		fallback, _ := json.Marshal(jsonEnvelope{
			OK:      false,
			Error:   "result_too_large",
			Message: "Browser result exceeded 8 MiB",
		})
		return fallback, "json", nil
	}
	return data, "json", nil
}

func encodeBatchJSON(env jsonEnvelope, steps []batchStepResult, failedStep int) ([]byte, string, error) {
	data, err := json.Marshal(env)
	if err != nil {
		return nil, "json", err
	}
	if len(data) <= maxJSONResultBytes {
		return data, "json", nil
	}
	stripped := make([]batchStepResult, len(steps))
	for i, s := range steps {
		s.Data = nil
		if s.BinaryBase64 != "" {
			s.BinaryBase64 = ""
			s.BinaryOmittedInBatch = true
		}
		stripped[i] = s
	}
	fallback, err := json.Marshal(jsonEnvelope{
		OK:      false,
		Error:   "result_too_large",
		Message: "Batch result exceeded 8 MiB; step data omitted",
		Data:    batchData{Steps: stripped, FailedStep: failedStep},
	})
	if err != nil {
		return nil, "json", err
	}
	return fallback, "json", nil
}
