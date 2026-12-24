package browser

import (
	"context"
	"errors"
	"io"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const (
	fixtureStoreID     = "abcdefghijklmnopabcdefghijklmnop"
	fixtureStoreOrigin = "chrome-extension://" + fixtureStoreID + "/"
)

func TestAllowedOrigins(t *testing.T) {
	const unpacked = "chrome-extension://ajaccdflanpgmplaajclagipabihdhcf/"
	for _, tt := range []struct {
		name, storeID string
		want          []string
	}{
		{"disabled", "", []string{unpacked}},
		{"distinct", fixtureStoreID, []string{unpacked, fixtureStoreOrigin}},
		{"duplicate", ExtensionID, []string{unpacked}},
		{"wrong length", fixtureStoreID[1:], []string{unpacked}},
		{"uppercase", strings.ToUpper(fixtureStoreID), []string{unpacked}},
		{"outside alphabet", "q" + fixtureStoreID[1:], []string{unpacked}},
		{"origin instead of ID", fixtureStoreOrigin, []string{unpacked}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := allowedOrigins(tt.storeID); !slices.Equal(got, tt.want) {
				t.Fatalf("allowedOrigins = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestClassifyOrigin(t *testing.T) {
	if ClassifyOrigin("chrome-extension://kbefeccjdoigfffocalbjhfeenpgdonf/") != OriginStore {
		t.Fatal("Store draft origin not accepted")
	}
	if ClassifyOrigin(AllowedOrigin) != OriginUnpacked ||
		ClassifyOrigin(fixtureStoreOrigin) != OriginDenied {
		t.Fatal("compiled allowlist should accept unpacked and reject the fixture Store ID")
	}
	if classifyOrigin(fixtureStoreOrigin, fixtureStoreID) != OriginStore {
		t.Fatal("configured Store origin not classified as Store")
	}
	if classifyOrigin(AllowedOrigin, ExtensionID) != OriginUnpacked {
		t.Fatal("a duplicate Store ID must not reclassify the unpacked origin")
	}

	for _, origin := range []string{
		"",
		"chrome-extension:///",
		"chrome-extension://pppppppppppppppppppppppppppppppp/",
		"Chrome-extension://" + fixtureStoreID + "/",
		"chrome-extension://" + strings.ToUpper(fixtureStoreID) + "/",
		"chrome-extension://user@" + fixtureStoreID + "/",
		"chrome-extension://" + fixtureStoreID + ":443/",
		"chrome-extension://%61" + fixtureStoreID[1:] + "/",
		strings.TrimSuffix(fixtureStoreOrigin, "/"),
		fixtureStoreOrigin + "/",
		fixtureStoreOrigin + "page.html",
		fixtureStoreOrigin + "?x=1",
		fixtureStoreOrigin + "#fragment",
		fixtureStoreOrigin + " ",
	} {
		if got := classifyOrigin(origin, fixtureStoreID); got != OriginDenied {
			t.Errorf("classifyOrigin(%q) = %v, want denied", origin, got)
		}
	}
}

func TestRunNativeHostDeniesBeforeDial(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native host transport is unsupported on Windows")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, origin := range []string{fixtureStoreOrigin, AllowedOrigin + "?", strings.TrimSuffix(AllowedOrigin, "/")} {
		err := RunNativeHost(ctx, origin, t.TempDir(), strings.NewReader(""), io.Discard)
		if !errors.Is(err, ErrUnexpectedOrigin) {
			t.Errorf("RunNativeHost(%q) = %v, want unexpected origin", origin, err)
		}
	}
}
