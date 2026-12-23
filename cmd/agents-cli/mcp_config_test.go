package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMCPConfigSpecsMatchWindowsAndUnixShims(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	cfgPath := filepath.Join(home, ".gemini", "config", "mcp_config.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0700); err != nil {
		t.Fatal(err)
	}
	raw := `{
  "mcpServers": {
    "alpha": {"command": "npx", "args": ["-y", "alpha-helper"]},
    "beta": {"command": "/usr/local/bin/python3", "args": ["/opt/tools/beta_relay.py"]},
    "remote": {"url": "https://example.invalid/mcp"}
  }
}`
	if err := os.WriteFile(cfgPath, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	specs := configuredMCPServers("agy")
	if len(specs) != 2 {
		t.Fatalf("specs=%d, want 2", len(specs))
	}
	matchedWin, matchedUnix, matchedPy := false, false, false
	for _, spec := range specs {
		if spec.matches("cmd.exe", `C:\WINDOWS\system32\cmd.exe /c ""C:\nodejs\npx.cmd" -y alpha-helper"`) {
			matchedWin = true
		}
		if spec.matches("", `/opt/homebrew/bin/node /opt/homebrew/bin/npx -y alpha-helper`) {
			matchedUnix = true
		}
		if spec.matches("", `/usr/local/bin/python3 /opt/tools/beta_relay.py`) {
			matchedPy = true
		}
		if spec.matches("pwsh.exe", `pwsh.exe -NoProfile -Command "git grep alpha-helper"`) {
			t.Fatal("inline shell tool call falsely matched MCP spec")
		}
		if spec.matches("", `/bin/zsh -c "rg alpha-helper"`) {
			t.Fatal("unix shell tool call falsely matched MCP spec")
		}
	}
	if !matchedWin || !matchedUnix || !matchedPy {
		t.Fatalf("expected matches win=%v unix=%v py=%v", matchedWin, matchedUnix, matchedPy)
	}
}
