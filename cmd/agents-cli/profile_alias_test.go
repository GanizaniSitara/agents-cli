//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVibeProfileDisplay(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	if err := os.MkdirAll(dataDir(), 0755); err != nil {
		t.Fatal(err)
	}
	profiles := `{"C:/profiles/second":"vibe2","C:/profiles/third":"vibe3"}`
	if err := os.WriteFile(filepath.Join(dataDir(), "vibe-profiles.json"), []byte(profiles), 0600); err != nil {
		t.Fatal(err)
	}
	aliases := readProfileAliases("vibe")
	for path, label := range map[string]string{"": "vibe", "C:/profiles/SECOND": "vibe2", "C:/profiles/third": "vibe3"} {
		s := Session{Tool: "vibe", Variant: aliases[profileKey(path)]}
		if got := s.displayTool(); got != label {
			t.Errorf("display = %q, want %q", got, label)
		}
	}
}

func TestLocalCodexProfileDisplay(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	if aliases := readProfileAliases("codex"); len(aliases) != 0 {
		t.Fatal("expected no aliases on a fresh installation")
	}
	if err := os.MkdirAll(dataDir(), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir(), "codex-profiles.json"), []byte(`{"C:/profiles/second":"codex2"}`), 0600); err != nil {
		t.Fatal(err)
	}
	aliases := readProfileAliases("codex")
	for path, want := range map[string]string{`c:\PROFILES\second`: "codex2", `C:\profiles\second-old`: "codex"} {
		s := Session{Tool: "codex", Variant: aliases[profileKey(path)]}
		if got := s.displayTool(); got != want {
			t.Errorf("display for %q = %q, want %q", path, got, want)
		}
	}
}
