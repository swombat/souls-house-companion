//go:build windows

package service

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/swombat/souls-house-companion/internal/linuxfs"
	"github.com/swombat/souls-house-companion/internal/runner"
	"golang.org/x/sys/windows"
)

func TestWindowsExecuteAlwaysDenied(t *testing.T) {
	for _, s := range []string{"", runner.Lifecycle, "windows-v1"} {
		if executeLifecycleAllowed(s) {
			t.Fatalf("executeLifecycleAllowed(%q) = true, want false on Windows v1", s)
		}
	}
}

func TestWindowsPlatformResultMapsUnsupportedAndPermission(t *testing.T) {
	if _, _, err := platformResult(nil, "json", linuxfs.ErrUnsupported); !errors.Is(err, ErrDenied) {
		t.Fatalf("unsupported err = %v, want ErrDenied", err)
	}
	for _, permErr := range []error{windows.ERROR_ACCESS_DENIED, os.ErrPermission} {
		data, format, err := platformResult([]byte("secret"), "binary", permErr)
		if err != nil || format != "json" || !strings.Contains(string(data), `"os_permission_denied"`) || !strings.Contains(string(data), `"windows"`) {
			t.Fatalf("permission err %v -> (%q, %q, %v)", permErr, string(data), format, err)
		}
	}
}
