package volumes

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateWindowsFolderPath(t *testing.T) {
	good := []struct {
		in   string
		want string
	}{
		{`c:\Users\RigTest\Documents`, `C:\Users\RigTest\Documents`},
		{`D:\`, `D:\`},
		{`C:\Shared\Project_2026`, `C:\Shared\Project_2026`},
	}
	for _, tc := range good {
		got, err := ValidateWindowsFolderPath(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("ValidateWindowsFolderPath(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	bad := []string{
		"",
		`C:`,
		`C:relative`,
		`\\server\share`,
		`\\?\C:\Users\RigTest`,
		`\\.\PhysicalDrive0`,
		`C:/Users/RigTest`,
		`C:\Users\RigTest\`,
		`C:\Users\..\Windows`,
		`C:\Users\.\RigTest`,
		`C:\Users\\RigTest`,
		`C:\Users\RigTest\file.txt:ads`,
		`C:\Users\RigTest\CON`,
		`C:\Users\RigTest\nul.txt`,
		`C:\Users\RigTest\COM1`,
		`C:\Users\RigTest\LPT9.log`,
		`C:\Users\RigTest\trailing.`,
		`C:\Users\RigTest\trailing `,
		"C:\\Users\\RigTest\\bad\x00name",
		`C:\Users\RigTest\bad*name`,
	}
	for _, raw := range bad {
		if got, err := ValidateWindowsFolderPath(raw); err == nil {
			t.Fatalf("ValidateWindowsFolderPath(%q) succeeded with %q, want error", raw, got)
		}
	}
}

func TestParseAndSaveWindowsFoldersConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, WindowsFoldersFile)
	cfg := WindowsFoldersConfig{
		Version: 1,
		Folders: []WindowsFolder{
			{Path: `c:\Users\RigTest\Shared`, Label: "Shared"},
		},
	}
	if err := SaveWindowsFoldersConfig(path, cfg); err != nil {
		t.Fatalf("SaveWindowsFoldersConfig: %v", err)
	}
	parsed, err := ParseWindowsFoldersConfig(strings.NewReader(`{"version":1,"folders":[{"path":"c:\\Users\\RigTest\\Shared","label":"Shared"}]}`))
	if err != nil {
		t.Fatalf("ParseWindowsFoldersConfig: %v", err)
	}
	if len(parsed.Folders) != 1 || parsed.Folders[0].Path != `C:\Users\RigTest\Shared` {
		t.Fatalf("unexpected parsed folders: %+v", parsed)
	}

	// Case-insensitive duplicates must fail closed.
	if _, err := ParseWindowsFoldersConfig(strings.NewReader(`{"version":1,"folders":[{"path":"C:\\Users\\RigTest\\Shared"},{"path":"c:\\users\\rigtest\\shared"}]}`)); err == nil {
		t.Fatal("expected duplicate case-insensitive folder to fail")
	}
	// Unknown fields must fail closed.
	if _, err := ParseWindowsFoldersConfig(strings.NewReader(`{"version":1,"folders":[],"extra":true}`)); err == nil {
		t.Fatal("expected unknown field to fail")
	}
}
