//go:build windows

package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unsafe"
)

func TestWatchActionSelfResolution(t *testing.T) {
	rows := []watchEntry{{Sample: watchSample{Session: Session{PID: 1, AgentPID: 11, Tool: "codex"}}}, {Sample: watchSample{Session: Session{PID: 2, AgentPID: 22, Tool: "claude"}}}}
	command := func(pid uint32) string {
		if pid == 11 {
			return `"C:\path with spaces\codex.exe" resume exact-thread`
		}
		return ""
	}
	if got, err := watchResolveSelf(rows, 999, "exact-thread", command); err != nil || got.PID != 1 {
		t.Fatalf("daemon caller: %+v %v", got, err)
	}
	if got, err := watchResolveSelf(rows, 2, "", command); err != nil || got.PID != 2 {
		t.Fatalf("console caller: %+v %v", got, err)
	}
	if _, err := watchResolveSelf(rows, 2, "wrong-thread", command); err == nil {
		t.Fatal("unmatched thread fell back to an unrelated console")
	}
	rows = append(rows, rows[0])
	if _, err := watchResolveSelf(rows, 1, "exact-thread", command); err == nil {
		t.Fatal("ambiguous conversation accepted")
	}
	if _, err := watchResolveSelf(rows[:1], 999, "exact-thread", func(uint32) string { return `codex.exe exec "resume exact-thread"` }); err == nil {
		t.Fatal("historical command prose selected a session")
	}
}

func TestWatchActionSelfResolutionVibeUnified(t *testing.T) {
	m := procMap{
		1:  {PID: 1, PPID: 0, Name: "explorer.exe"},
		2:  {PID: 2, PPID: 1, Name: "cmd.exe"},
		3:  {PID: 3, PPID: 2, Name: "vibe.exe"},
		4:  {PID: 4, PPID: 3, Name: "python.exe"},
		5:  {PID: 5, PPID: 4, Name: "python.exe"},
		6:  {PID: 6, PPID: 5, Name: "vibe-rs.exe"},
		7:  {PID: 7, PPID: 6, Name: "vibe-app-server.exe"},
		8:  {PID: 8, PPID: 7, Name: "python.exe"},
		9:  {PID: 9, PPID: 8, Name: "python.exe"},
		10: {PID: 10, PPID: 9, Name: "bash.exe"},
		11: {PID: 11, PPID: 10, Name: "agents-cli.exe"},
	}
	root, kind := m.rootOf(m[11])
	if root.PID != 2 || kind != "window" {
		t.Fatalf("unified Vibe tool caller: root %d kind %s, want cmd root 2", root.PID, kind)
	}
	rows := []watchEntry{{Sample: watchSample{Session: Session{PID: 2, AgentPID: 3, Tool: "vibe"}}}}
	got, err := watchResolveSelf(rows, root.PID, "", func(uint32) string { return "" })
	if err != nil || got.PID != 2 {
		t.Fatalf("unified Vibe self resolution: %+v %v", got, err)
	}
}

func TestWatchSessionActionMessage(t *testing.T) {
	a := &watchApp{tracker: newWatchTracker(time.Second)}
	s := watchSample{Session: Session{PID: 7, State: "busy"}, RootStarted: "original", HWND: 8}
	a.tracker.observe(s, time.Now())
	b, _ := json.Marshal(watchSessionAction{Action: "park", Sample: s})
	data := watchCopyData{Tag: watchSessionActionTag, Size: uint32(len(b)), Data: uintptr(unsafe.Pointer(&b[0]))}
	if a.receiveSessionAction(uintptr(unsafe.Pointer(&data))) != 1 || !a.tracker.entries[7].Parked {
		t.Fatal("native message did not apply parking")
	}
	data.Tag++
	if a.receiveSessionAction(uintptr(unsafe.Pointer(&data))) != 0 {
		t.Fatal("unrelated copydata accepted")
	}
	data.Tag = watchSessionActionTag
	data.Size = 16385
	if a.receiveSessionAction(uintptr(unsafe.Pointer(&data))) != 0 {
		t.Fatal("oversize payload accepted")
	}
}

func TestWatchSessionActionsAreIdempotentAndIdentityChecked(t *testing.T) {
	a := &watchApp{tracker: newWatchTracker(time.Second)}
	s := watchSample{Session: Session{PID: 1, AgentPID: 2, State: "busy", Started: "original"}, RootStarted: "original", HWND: 3}
	a.tracker.observe(s, time.Now())
	for _, action := range []string{"park", "park", "unpark", "unpark"} {
		if !a.applySessionAction(watchSessionAction{Action: action, Sample: s}) {
			t.Fatal("action refused", action)
		}
		if a.tracker.entries[1].Parked != (action == "park") {
			t.Fatal("repeated action toggled parking")
		}
	}
	for _, change := range []func(*watchSample){func(s *watchSample) { s.RootStarted = "reused" }, func(s *watchSample) { s.AgentPID++ }, func(s *watchSample) { s.HWND++ }} {
		stale := s
		change(&stale)
		if a.applySessionAction(watchSessionAction{Action: "park", Sample: stale}) {
			t.Fatal("changed identity accepted")
		}
	}
	if a.applySessionAction(watchSessionAction{Action: "shelve", Sample: s}) {
		t.Fatal("parking IPC allowed a close action")
	}
}

func TestCLIShelveRefusesUnsupportedToolsWithoutModalDialog(t *testing.T) {
	dir := t.TempDir()
	for _, tool := range []string{"agy", "vibe", "copilot"} {
		_, err := runCLIShelve(dir, "123", watchSample{Session: Session{PID: 123, Tool: tool}}, 999)
		if err == nil || !strings.Contains(err.Error(), "Verified shelving is not yet available for "+tool) {
			t.Fatalf("tool %s did not return structured CLI error: %v", tool, err)
		}
	}
}
