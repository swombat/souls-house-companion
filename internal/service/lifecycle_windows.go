//go:build windows

package service

import (
	"errors"
	"os"

	"github.com/swombat/souls-house-companion/internal/linuxfs"
	"golang.org/x/sys/windows"
)

// Windows v1 is strictly read-only; execute is never authorized.
func executeLifecycleAllowed(_ string) bool { return false }

func platformResult(data []byte, format string, err error) ([]byte, string, error) {
	if errors.Is(err, linuxfs.ErrUnsupported) {
		return nil, "json", ErrDenied
	}
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, os.ErrPermission) {
		return []byte(`{"status":"os_permission_denied","platform":"windows","possible_causes":["ACL","Defender Controlled Folder Access"],"outside_grant":false}`), "json", nil
	}
	return data, format, err
}
