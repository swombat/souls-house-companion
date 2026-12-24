package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/swombat/souls-house-companion/internal/browser"
)

func TestRunRejectsNonAllowlistedNativeOrigin(t *testing.T) {
	t.Setenv("HOME", "")
	for _, origin := range []string{
		"chrome-extension://abcdefghijklmnopabcdefghijklmnop/",
		strings.TrimSuffix(browser.AllowedOrigin, "/"),
		browser.AllowedOrigin + "?",
	} {
		if err := run([]string{origin}); !errors.Is(err, browser.ErrUnexpectedOrigin) {
			t.Errorf("run(%q) = %v, want unexpected origin before home lookup", origin, err)
		}
	}
}
