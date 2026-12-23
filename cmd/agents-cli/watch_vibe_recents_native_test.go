//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Exercises the installed Vibe with a disposable conversation.
func TestVibeRecentNative(t *testing.T) {
	if os.Getenv("AGENTS_TEST_VIBE_RECENTS") != "1" {
		t.Skip("requires installed Vibe and an interactive Windows desktop")
	}
	exe, err := exec.LookPath("vibe.exe")
	t.Setenv("AGENTS_CLI_TEST_SHELF", "1")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	state := t.TempDir()
	pid, err := shelfStartConsole(exe, []string{exe, "--trust", "--workdir", dir, "Reply with OK only. This is a disposable Recents test. Do not use tools."}, dir, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	closeFixture := func(pid uint32) {
		h := shelfConsoleHWND(pid)
		if h == 0 || watchWindowClass(h) != "ConsoleWindowClass" {
			t.Fatalf("fixture %d has no dedicated console", pid)
		}
		wp := watchWindowPID(h)
		s := watchSample{Session: Session{PID: pid, AgentPID: pid, Tool: "vibe"}, HWND: h, RootStarted: startTime(pid).Format(time.RFC3339Nano), WindowPID: wp, WindowStarted: startTime(wp).Format(time.RFC3339Nano)}
		if err := watchCloseSession(s); err != nil {
			t.Fatal(err)
		}
		for until := time.Now().Add(12 * time.Second); time.Now().Before(until); {
			if !isAlive(pid) {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("fixture %d stayed open", pid)
	}
	waitRecord := func(pid uint32) *recentSession {
		for until := time.Now().Add(time.Minute); time.Now().Before(until) && isAlive(pid); {
			if r := vibeRecent(pid); r != nil && filepath.Clean(r.Directory) == filepath.Clean(dir) {
				return r
			}
			time.Sleep(300 * time.Millisecond)
		}
		t.Fatalf("no matching Vibe journal for disposable PID %d", pid)
		return nil
	}
	t.Cleanup(func() {
		if isAlive(pid) {
			closeFixture(pid)
		}
	})
	r := waitRecord(pid)
	closeFixture(pid)
	if err := reopenRecent(state, feedEvent{Tool: "vibe", Reopen: r}); err != nil {
		t.Fatal(err)
	}
	entries, err := shelfRead(filepath.Join(state, "recents"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("resume entries: %d, error: %v", len(entries), err)
	}
	reopened := entries[0].ResumedPID
	defer closeFixture(reopened)
	if got := waitRecord(reopened); *got != *r {
		t.Fatalf("resumed different conversation: %v", got)
	}
}
