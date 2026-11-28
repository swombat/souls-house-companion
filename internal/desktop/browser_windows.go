//go:build windows

package desktop

import "context"

func (s *Supervisor) launchBrowser(_ context.Context, _ string) error { return errDesktopUnsupported }
func browserEndpoint(_ string) (string, error)                        { return "", errDesktopUnsupported }
