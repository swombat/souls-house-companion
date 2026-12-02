package winres

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestRenderMarkICOAndBuildCOFF(t *testing.T) {
	ico := RenderMarkICO(MarkRunning, false)
	if len(ico) < 6+4*16 {
		t.Fatalf("ico too small: %d bytes", len(ico))
	}
	if count := binary.LittleEndian.Uint16(ico[4:6]); count != 4 {
		t.Fatalf("ico image count = %d, want 4", count)
	}

	manifest := DefaultManifest("souls.house.companion", "souls.house companion")
	if !bytes.Contains(manifest, []byte(`level="asInvoker"`)) ||
		!bytes.Contains(manifest, []byte(`PerMonitorV2`)) ||
		!bytes.Contains(manifest, []byte(`{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}`)) {
		t.Fatal("manifest missing required asInvoker, PerMonitorV2, or Win10/11 supportedOS")
	}

	for _, tc := range []struct {
		arch    string
		machine uint16
	}{
		{"amd64", machineAMD64},
		{"arm64", machineARM64},
	} {
		coff, err := BuildCOFF(tc.arch, manifest, ico)
		if err != nil {
			t.Fatalf("BuildCOFF(%s): %v", tc.arch, err)
		}
		if got := binary.LittleEndian.Uint16(coff[0:2]); got != tc.machine {
			t.Fatalf("COFF(%s) machine = 0x%x, want 0x%x", tc.arch, got, tc.machine)
		}
		if !bytes.Contains(coff, []byte(`requestedExecutionLevel`)) {
			t.Fatalf("COFF(%s) missing manifest payload", tc.arch)
		}
	}
}
