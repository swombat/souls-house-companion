//go:build windows

package desktop

import "os/exec"

func setProcessGroup(_ *exec.Cmd) {}
func terminateProcessGroup(_ int) {}
func killProcessGroup(_ int)      {}
func checkBinary(_ string) error  { return errDesktopUnsupported }
