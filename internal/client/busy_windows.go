//go:build windows

package client

// The Windows app has no updater to wait for a quiet moment.

func MarkBusy(string) func() { return func() {} }

func Busy(string) bool { return false }
