package linuxfs

import "testing"

func TestValidateWindowsRelPath(t *testing.T) {
	good := []string{
		".",
		"readme.txt",
		"notes/2026/summary.md",
		"folder with spaces/file-1_ok.json",
		".hidden",
	}
	for _, p := range good {
		if !validateWindowsRelPath(p) {
			t.Fatalf("validateWindowsRelPath(%q) = false, want true", p)
		}
	}

	bad := []string{
		"",
		"/",
		"/abs",
		"a/",
		"a//b",
		"..",
		"a/../b",
		"a/./b",
		`a\b`,
		`\\server\share`,
		`C:foo`,
		`C:/foo`,
		`file.txt:secret`,
		`file.txt::$DATA`,
		`dir/CON`,
		`dir/nul.txt`,
		`dir/COM1`,
		`dir/LPT9.log`,
		`dir/conin$`,
		`dir/trailing.`,
		`dir/trailing `,
		`dir/bad*glob`,
		`dir/bad?char`,
		"dir/nul\x00byte",
	}
	for _, p := range bad {
		if validateWindowsRelPath(p) {
			t.Fatalf("validateWindowsRelPath(%q) = true, want false", p)
		}
	}
}

func TestWindowsPathDeniedAndPrefixMatch(t *testing.T) {
	if !windowsPathDenied([]string{"Secret/Sub"}, "secret/sub/file.txt") {
		t.Fatal("expected case-insensitive protected subtree match")
	}
	if windowsPathDenied([]string{"Secret"}, "SecretOther/file.txt") {
		t.Fatal("prefix without separator must not match")
	}
	if !canonicalWindowsPrefixMatch(`\\?\C:\Users\RigTest\Shared`, `\\?\c:\users\rigtest\shared\a\b.txt`) {
		t.Fatal("expected case-insensitive prefix match")
	}
	if canonicalWindowsPrefixMatch(`\\?\C:\Users\RigTest\Shared`, `\\?\C:\Users\RigTest\Shared2\a.txt`) {
		t.Fatal("sibling prefix must not match")
	}
	if !canonicalWindowsPrefixMatch(`\\?\C:\`, `\\?\C:\file.txt`) {
		t.Fatal("drive root prefix should match children")
	}
}
