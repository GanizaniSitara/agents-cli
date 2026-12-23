//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAGYRuntimeWorkAndOwnership(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	start := time.Date(2026, 11, 8, 18, 0, 0, 0, time.UTC)
	s := Session{Tool: "agy", PID: 10, AgentPID: 11, Started: start.Format(time.RFC3339)}
	m := procMap{
		10: {PID: 10, Name: "cmd.exe"},
		11: {PID: 11, PPID: 10, Name: "agy.exe"},
		12: {PID: 12, PPID: 11, Name: "python.exe", Cmd: `python.exe c:/example/example-stdio-bridge.py`},
		13: {PID: 13, PPID: 11, Name: "pwsh.exe", Cmd: `pwsh.exe -NoProfile -Command "python example_job.py"`},
		14: {PID: 14, PPID: 13, Name: "python.exe", Cmd: `python.exe example_job.py`},
		15: {PID: 15, PPID: 11, Name: "codex.exe", Cmd: `codex.exe exec "example prompt"`},
		16: {PID: 16, PPID: 99, Name: "python.exe", Cmd: `python.exe unrelated.py`},
	}
	started := func(pid uint32) time.Time { return start.Add(time.Duration(pid-10) * time.Second) }
	command := func(pid uint32) string { return m[pid].Cmd }
	if got := agentRuntimeWork(s, m, command, started); got != 3 {
		t.Fatalf("work processes=%d, want shell, command and noninteractive agent", got)
	}
	delete(m, 13)
	delete(m, 14)
	delete(m, 15)
	if got := agentRuntimeWork(s, m, command, started); got != 0 {
		t.Fatalf("MCP bridge/unrelated process counted as work: %d", got)
	}
	m[13] = &proc{PID: 13, PPID: 11, Name: "pwsh.exe", Cmd: "pwsh.exe -File example.ps1"}
	stale := func(pid uint32) time.Time {
		if pid == 13 {
			return start.Add(-time.Hour)
		}
		return started(pid)
	}
	if got := agentRuntimeWork(s, m, command, stale); got != 0 {
		t.Fatalf("stale child ancestry counted: %d", got)
	}
	s.Started = start.Add(-time.Hour).Format(time.RFC3339)
	if got := agentRuntimeWork(s, m, command, started); got != 0 {
		t.Fatalf("reused session root counted: %d", got)
	}
}

func TestAGYRuntimeStateDoesNotLatchOrHideApproval(t *testing.T) {
	for _, state := range []string{"idle", "unknown"} {
		if got := agyRuntimeState(state, 1); got != "busy" {
			t.Fatalf("live child hidden by %s composer: %s", state, got)
		}
		if got := agyRuntimeState(state, 0); got != state {
			t.Fatalf("finished child left state latched: %s", got)
		}
	}
	if got := agyRuntimeState("prompt", 1); got != "prompt" {
		t.Fatalf("child work hid approval: %s", got)
	}
}

func TestEmptyConsoleRetryBounded(t *testing.T) {
	for _, recover := range []bool{true, false} {
		calls, sleeps := 0, 0
		result := peekWithBlankRetry(func() *peekResult {
			calls++
			if calls == 2 && recover {
				return &peekResult{Lines: []string{"⣟ Reading file..."}}
			}
			return &peekResult{Lines: []string{"", "   "}}
		}, func(d time.Duration) {
			sleeps++
			if d != 20*time.Millisecond {
				t.Fatal(d)
			}
		})
		if calls != 2 || sleeps != 1 || recover && len(trimBlankTail(result.Lines)) == 0 {
			t.Fatalf("incorrect bounded retry: calls=%d sleeps=%d result=%+v", calls, sleeps, result)
		}
	}
}

func TestConfiguredMCPServersExcludedWithoutHidingRealShellWork(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	cfgPath := filepath.Join(home, ".gemini", "config", "mcp_config.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := `{
  "mcpServers": {
    "alpha": {
      "command": "npx",
      "args": ["-y", "alpha-helper"]
    },
    "beta": {
      "command": "C:/python312/python.exe",
      "args": ["C:\\tools\\beta_relay.py"]
    },
    "remote": {
      "url": "https://example.invalid/mcp"
    }
  }
}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}

	start := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	s := Session{Tool: "agy", PID: 20, AgentPID: 21, Started: start.Format(time.RFC3339)}
	m := procMap{
		20: {PID: 20, Name: "cmd.exe"},
		21: {PID: 21, PPID: 20, Name: "agy.exe"},
		22: {PID: 22, PPID: 21, Name: "python.exe", Cmd: `C:/python312/python.exe C:/tools/beta_relay.py`},
		23: {PID: 23, PPID: 21, Name: "cmd.exe", Cmd: `C:\WINDOWS\system32\cmd.exe /c ""C:\nodejs\npx.cmd" -y alpha-helper"`},
		24: {PID: 24, PPID: 23, Name: "node.exe", Cmd: `"C:\nodejs\node.exe" "C:\nodejs\node_modules\npm\bin\npx-cli.js" -y alpha-helper`},
		25: {PID: 25, PPID: 24, Name: "cmd.exe", Cmd: `C:\WINDOWS\system32\cmd.exe /d /s /c alpha-helper`},
		26: {PID: 26, PPID: 25, Name: "node.exe", Cmd: `"node" "C:\npm-cache\_npx\hash\node_modules\alpha-helper\cli.bundle.mjs"`},
	}
	started := func(pid uint32) time.Time { return start.Add(time.Duration(pid-20) * time.Second) }
	command := func(pid uint32) string { return m[pid].Cmd }
	if got := agentRuntimeWork(s, m, command, started); got != 0 {
		t.Fatalf("configured MCP server trees counted as work: %d", got)
	}

	// Real shell tool calls mentioning "mcp" or a configured package name must still count.
	m[27] = &proc{PID: 27, PPID: 21, Name: "pwsh.exe", Cmd: `pwsh.exe -NoProfile -Command "go test ./mcp/..."`}
	m[28] = &proc{PID: 28, PPID: 27, Name: "go.exe", Cmd: `go.exe test ./mcp/...`}
	m[29] = &proc{PID: 29, PPID: 21, Name: "pwsh.exe", Cmd: `pwsh.exe -NoProfile -Command "git grep alpha-helper"`}
	if got := agentRuntimeWork(s, m, command, started); got != 3 {
		t.Fatalf("real shell work hidden by MCP filtering: got %d, want 3", got)
	}
}
