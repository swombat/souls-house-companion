//go:build windows && winsetup_embed

package main

import _ "embed"

//go:embed payload/souls-house-companion-app.exe
var embeddedAppExe []byte

//go:embed payload/souls-house-companion.exe
var embeddedCLIExe []byte
