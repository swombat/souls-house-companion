package client

import "path/filepath"

// BusyFile is held with a shared lock while an operation runs, so an automatic
// update can wait for a quiet moment. The lock dies with the process, so a
// crash never leaves the computer looking busy.
const BusyFile = "busy.lock"

func busyPath(dir string) string { return filepath.Join(dir, BusyFile) }
