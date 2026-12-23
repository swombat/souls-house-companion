package browser

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
)

const (
	MaxInputBytes  = 256 << 10
	MaxBatchSteps  = 16
	MaxTimeoutSecs = 120
)

// Step is one validated browser verb call.
type Step struct {
	Command     string
	Params      map[string]any
	HasTabID    bool
	TabID       int
	ProfileID   string
	RequiresTab bool
	Mutating    bool
}

// Request is a validated single or batched browser operation.
type Request struct {
	IsBatch        bool
	Steps          []Step
	TimeoutSeconds int
}

var allowedKeys = map[string]map[string]bool{
	"tabs":       keySet("command", "profile_id"),
	"open":       keySet("command", "url", "profile_id"),
	"navigate":   keySet("command", "tab_id", "profile_id", "url", "action"),
	"close":      keySet("command", "tab_id", "profile_id"),
	"read_page":  keySet("command", "tab_id", "profile_id", "mode", "max_depth", "root_ref"),
	"find":       keySet("command", "tab_id", "profile_id", "query", "limit"),
	"click":      keySet("command", "tab_id", "profile_id", "ref", "x", "y", "button", "count"),
	"type":       keySet("command", "tab_id", "profile_id", "text", "ref", "clear"),
	"press":      keySet("command", "tab_id", "profile_id", "key"),
	"scroll":     keySet("command", "tab_id", "profile_id", "ref", "x", "y", "delta_x", "delta_y"),
	"screenshot": keySet("command", "tab_id", "profile_id", "format", "full_page"),
	"dialog":     keySet("command", "tab_id", "profile_id", "action", "prompt_text"),
	"eval":       keySet("command", "tab_id", "profile_id", "expression", "await_promise"),
	"console":    keySet("command", "tab_id", "profile_id", "limit", "clear"),
	"network":    keySet("command", "tab_id", "profile_id", "limit", "clear"),
}

func keySet(keys ...string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

// ParseRequest validates a raw CompanionOperationInput JSON payload.
func ParseRequest(raw []byte) (Request, error) {
	if len(raw) == 0 || len(raw) > MaxInputBytes {
		return Request{}, ErrInvalid
	}
	var top map[string]json.RawMessage
	if strictDecode(raw, &top) != nil {
		return Request{}, ErrInvalid
	}
	req := Request{TimeoutSeconds: 30}
	if tRaw, ok := top["timeout_seconds"]; ok {
		n, err := parseIntRange(tRaw, 1, MaxTimeoutSecs)
		if err != nil {
			return Request{}, ErrInvalid
		}
		req.TimeoutSeconds = n
		delete(top, "timeout_seconds")
	}
	cmdRaw, ok := top["command"]
	if !ok {
		return Request{}, ErrInvalid
	}
	var cmd string
	if json.Unmarshal(cmdRaw, &cmd) != nil {
		return Request{}, ErrInvalid
	}
	if cmd == "batch" {
		if len(top) != 2 {
			return Request{}, ErrInvalid
		}
		stepsRaw, ok := top["steps"]
		if !ok {
			return Request{}, ErrInvalid
		}
		var rawSteps []map[string]json.RawMessage
		if strictDecode(stepsRaw, &rawSteps) != nil || len(rawSteps) == 0 || len(rawSteps) > MaxBatchSteps {
			return Request{}, ErrInvalid
		}
		req.IsBatch = true
		// Track whether a tab_id will be in scope for each step so a batch
		// that needs a tab_id before any open/explicit tab_id fails upfront.
		// knownTabID is >0 when the carried-over tab came from an explicit
		// tab_id and 0 when it came from an open step whose ID is assigned at
		// runtime.
		hasTabInScope := false
		knownTabID := 0
		for _, rs := range rawSteps {
			step, err := parseStep(rs, true)
			if err != nil {
				return Request{}, ErrInvalid
			}
			if step.RequiresTab && !step.HasTabID && !hasTabInScope {
				return Request{}, ErrInvalid
			}
			// A tab-dependent step that omits tab_id inherits both tab_id and
			// profile_id together from the prior step; naming a profile_id
			// without a tab_id would risk pairing a tab from one profile with
			// another.
			if step.RequiresTab && !step.HasTabID && step.ProfileID != "" {
				return Request{}, ErrInvalid
			}
			switch step.Command {
			case "open":
				hasTabInScope = true
				knownTabID = 0
			case "close":
				if !step.HasTabID {
					hasTabInScope = false
					knownTabID = 0
				} else if hasTabInScope && (knownTabID == 0 || knownTabID == step.TabID) {
					hasTabInScope = false
					knownTabID = 0
				}
			default:
				if step.HasTabID {
					hasTabInScope = true
					knownTabID = step.TabID
				}
			}
			req.Steps = append(req.Steps, step)
		}
		return req, nil
	}
	step, err := parseStep(top, false)
	if err != nil {
		return Request{}, ErrInvalid
	}
	req.Steps = []Step{step}
	return req, nil
}

func parseStep(fields map[string]json.RawMessage, inBatch bool) (Step, error) {
	var cmd string
	if cmdRaw, ok := fields["command"]; !ok || json.Unmarshal(cmdRaw, &cmd) != nil {
		return Step{}, ErrInvalid
	}
	allowed, ok := allowedKeys[cmd]
	if !ok {
		return Step{}, ErrInvalid
	}
	for k := range fields {
		if !allowed[k] {
			return Step{}, ErrInvalid
		}
	}

	step := Step{
		Command:     cmd,
		Params:      map[string]any{},
		RequiresTab: cmd != "tabs" && cmd != "open",
	}

	if raw, ok := fields["profile_id"]; ok {
		s, err := parseString(raw, 1, 128)
		if err != nil {
			return Step{}, ErrInvalid
		}
		step.ProfileID = s
		step.Params["profile_id"] = s
	}
	if raw, ok := fields["tab_id"]; ok {
		id, err := parseIntRange(raw, 1, math.MaxInt32)
		if err != nil {
			return Step{}, ErrInvalid
		}
		step.HasTabID = true
		step.TabID = id
		step.Params["tab_id"] = id
	}
	if step.RequiresTab && !inBatch && !step.HasTabID {
		return Step{}, ErrInvalid
	}

	switch cmd {
	case "tabs":
		step.Mutating = false
	case "open":
		step.Mutating = true
		u, err := parseURL(fields["url"])
		if err != nil {
			return Step{}, ErrInvalid
		}
		step.Params["url"] = u
	case "navigate":
		step.Mutating = true
		_, hasURL := fields["url"]
		_, hasAction := fields["action"]
		if hasURL == hasAction {
			return Step{}, ErrInvalid
		}
		if hasURL {
			u, err := parseURL(fields["url"])
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["url"] = u
		} else {
			act, err := parseEnum(fields["action"], "back", "forward", "reload")
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["action"] = act
		}
	case "close":
		step.Mutating = true
	case "read_page":
		step.Mutating = false
		if raw, ok := fields["mode"]; ok {
			m, err := parseEnum(raw, "interactive", "all", "text")
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["mode"] = m
		}
		if raw, ok := fields["max_depth"]; ok {
			d, err := parseIntRange(raw, 1, 32)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["max_depth"] = d
		}
		if raw, ok := fields["root_ref"]; ok {
			r, err := parseString(raw, 1, 128)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["root_ref"] = r
		}
	case "find":
		step.Mutating = false
		q, err := parseString(fields["query"], 1, 1024)
		if err != nil {
			return Step{}, ErrInvalid
		}
		step.Params["query"] = q
		if raw, ok := fields["limit"]; ok {
			l, err := parseIntRange(raw, 1, 200)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["limit"] = l
		}
	case "click":
		step.Mutating = true
		_, hasRef := fields["ref"]
		_, hasX := fields["x"]
		_, hasY := fields["y"]
		if hasX != hasY {
			return Step{}, ErrInvalid
		}
		if !hasRef && !hasX {
			return Step{}, ErrInvalid
		}
		if hasRef && hasX {
			return Step{}, ErrInvalid
		}
		if hasRef {
			r, err := parseString(fields["ref"], 1, 128)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["ref"] = r
		} else {
			x, err := parseFloat(fields["x"])
			if err != nil {
				return Step{}, ErrInvalid
			}
			y, err := parseFloat(fields["y"])
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["x"] = x
			step.Params["y"] = y
		}
		if raw, ok := fields["button"]; ok {
			b, err := parseEnum(raw, "left", "right", "middle")
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["button"] = b
		}
		if raw, ok := fields["count"]; ok {
			c, err := parseIntRange(raw, 1, 3)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["count"] = c
		}
	case "type":
		step.Mutating = true
		txt, err := parseString(fields["text"], 0, 100<<10)
		if err != nil {
			return Step{}, ErrInvalid
		}
		step.Params["text"] = txt
		if raw, ok := fields["ref"]; ok {
			r, err := parseString(raw, 1, 128)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["ref"] = r
		}
		if raw, ok := fields["clear"]; ok {
			b, err := parseBool(raw)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["clear"] = b
		}
	case "press":
		step.Mutating = true
		k, err := parseString(fields["key"], 1, 64)
		if err != nil {
			return Step{}, ErrInvalid
		}
		step.Params["key"] = k
	case "scroll":
		step.Mutating = true
		_, hasX := fields["x"]
		_, hasY := fields["y"]
		if hasX != hasY {
			return Step{}, ErrInvalid
		}
		if raw, ok := fields["ref"]; ok {
			r, err := parseString(raw, 1, 128)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["ref"] = r
		}
		if hasX {
			x, err := parseFloat(fields["x"])
			if err != nil {
				return Step{}, ErrInvalid
			}
			y, err := parseFloat(fields["y"])
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["x"] = x
			step.Params["y"] = y
		}
		if raw, ok := fields["delta_x"]; ok {
			dx, err := parseFloat(raw)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["delta_x"] = dx
		}
		if raw, ok := fields["delta_y"]; ok {
			dy, err := parseFloat(raw)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["delta_y"] = dy
		}
	case "screenshot":
		step.Mutating = false
		if raw, ok := fields["format"]; ok {
			f, err := parseEnum(raw, "png", "jpeg")
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["format"] = f
		}
		if raw, ok := fields["full_page"]; ok {
			b, err := parseBool(raw)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["full_page"] = b
		}
	case "dialog":
		step.Mutating = true
		act, err := parseEnum(fields["action"], "accept", "dismiss")
		if err != nil {
			return Step{}, ErrInvalid
		}
		step.Params["action"] = act
		if raw, ok := fields["prompt_text"]; ok {
			pt, err := parseString(raw, 0, 10<<10)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["prompt_text"] = pt
		}
	case "eval":
		step.Mutating = true
		expr, err := parseString(fields["expression"], 1, 100<<10)
		if err != nil {
			return Step{}, ErrInvalid
		}
		step.Params["expression"] = expr
		if raw, ok := fields["await_promise"]; ok {
			b, err := parseBool(raw)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["await_promise"] = b
		}
	case "console", "network":
		step.Mutating = false
		if raw, ok := fields["limit"]; ok {
			l, err := parseIntRange(raw, 1, 200)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["limit"] = l
		}
		if raw, ok := fields["clear"]; ok {
			b, err := parseBool(raw)
			if err != nil {
				return Step{}, ErrInvalid
			}
			step.Params["clear"] = b
			step.Mutating = b
		}
	}
	return step, nil
}

func parseString(raw json.RawMessage, minLen, maxLen int) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("missing string")
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", errors.New("not a string")
	}
	if len(s) < minLen || len(s) > maxLen {
		return "", errors.New("string length out of range")
	}
	return s, nil
}

func parseURL(raw json.RawMessage) (string, error) {
	u, err := parseString(raw, 1, 8192)
	if err != nil {
		return "", err
	}
	lower := strings.ToLower(u)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return "", errors.New("unsupported URL scheme")
	}
	return u, nil
}

func parseEnum(raw json.RawMessage, allowed ...string) (string, error) {
	s, err := parseString(raw, 1, 64)
	if err != nil {
		return "", err
	}
	for _, a := range allowed {
		if s == a {
			return s, nil
		}
	}
	return "", errors.New("invalid enum value")
}

func parseIntRange(raw json.RawMessage, minVal, maxVal int) (int, error) {
	if len(raw) == 0 {
		return 0, errors.New("missing int")
	}
	var f float64
	if json.Unmarshal(raw, &f) != nil || math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return 0, errors.New("not an integer")
	}
	if f < float64(minVal) || f > float64(maxVal) {
		return 0, errors.New("integer out of range")
	}
	return int(f), nil
}

func parseFloat(raw json.RawMessage) (float64, error) {
	if len(raw) == 0 {
		return 0, errors.New("missing number")
	}
	var f float64
	if json.Unmarshal(raw, &f) != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, errors.New("not a finite number")
	}
	return f, nil
}

func parseBool(raw json.RawMessage) (bool, error) {
	if len(raw) == 0 {
		return false, errors.New("missing bool")
	}
	var b bool
	if json.Unmarshal(raw, &b) != nil {
		return false, errors.New("not a bool")
	}
	return b, nil
}
