//go:build windows && !winsetup_embed

package main

var (
	embeddedAppExe []byte
	embeddedCLIExe []byte
)
