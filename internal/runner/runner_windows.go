//go:build windows

// Windows v1 is strictly read-only; command execution fails closed.
package runner

import (
	"context"
	"errors"
	"time"
)

const (
	Lifecycle   = "windows-execute-unsupported-v1"
	MaxTimeout  = 300 * time.Second
	OutputLimit = 1 << 20
)

var (
	ErrInvalid     = errors.New("execute: invalid request")
	ErrStart       = errors.New("execute: supervisor unavailable")
	ErrRun         = errors.New("execute: supervisor failed")
	ErrCleanup     = errors.New("execute: process cleanup unconfirmed")
	ErrUnsupported = errors.New("execute: unsupported on Windows v1")
)

type Request struct {
	Argv    []string
	Cwd     string
	Stdin   []byte
	Timeout time.Duration
}

type Result struct {
	Stdout, Stderr                   []byte
	StdoutTruncated, StderrTruncated bool
	ExitCode                         int
	PossibleEscapedDescendants       int
	EscapeScanUnavailable            bool
	PossibleEscapedCandidates        []EscapeCandidate
	EscapeCandidatesTruncated        bool
}

func Execute(_ context.Context, _ Request) (Result, error) {
	return Result{ExitCode: -1}, ErrUnsupported
}
