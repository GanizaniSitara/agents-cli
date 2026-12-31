//go:build windows

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func parkedRenameSample() watchSample {
	return watchSample{Session: Session{PID: 7, AgentPID: 8, Tool: "vibe", Title: "Vibe", State: "idle", Started: "root"}, RootStarted: "root", HWND: 9, ConsoleHWND: 9, NamingAgentStarted: "agent"}
}

func TestParkedRowFollowsRename(t *testing.T) {
	w := newWatchTracker(time.Second)
	s := parkedRenameSample()
	w.observe(s, time.Now())
	if !w.togglePark(s) {
		t.Fatal("not parked")
	}
	dir := t.TempDir()
	b, err := json.Marshal(watchReceipt{PID: 42, Sessions: []watchEntry{*w.entries[7]}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "status.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	saved := watchParkedSamples(dir, 42)[7]
	w.renameParked(watchParkedIdentity(saved, Session{PID: 7}, "New title", nil, false))
	e := w.entries[7]
	if e.Sample.Title != "New title" || !e.Parked || e.Attention || e.Sample.State != "idle" {
		t.Fatalf("title rename: %+v", e)
	}
	w.renameParked(watchParkedIdentity(saved, Session{PID: 7, Name: "LABEL"}, "New title", nil, false))
	if watchRowLabel(e.Sample) != "LABEL" {
		t.Fatalf("label rename: %q", watchRowLabel(e.Sample))
	}
	names := map[string]watchNameRecord{watchNameKey(saved): {Name: "SAVED"}}
	w.renameParked(watchParkedIdentity(saved, Session{PID: 7}, "SAVED", names, false))
	if watchRowLabel(e.Sample) != "SAVED" {
		t.Fatalf("saved name: %q", watchRowLabel(e.Sample))
	}
}

func TestParkedRenameIgnoresSharedWindowAndOtherSessions(t *testing.T) {
	s := parkedRenameSample()
	s.HWND = 10 // Terminal window; its caption is the active tab's.
	if got := watchParkedIdentity(s, Session{}, "Another tab", nil, false); got.Title != "Vibe" {
		t.Fatalf("took another tab's title: %q", got.Title)
	}
	w := newWatchTracker(time.Second)
	w.observe(s, time.Now())
	renamed := s
	renamed.Title = "Stale"
	w.renameParked(renamed)
	if w.entries[7].Sample.Title != "Vibe" {
		t.Fatal("changed an unparked row")
	}
	w.togglePark(s)
	renamed.RootStarted = "other"
	w.renameParked(renamed)
	if w.entries[7].Sample.Title != "Vibe" {
		t.Fatal("changed a replaced session")
	}
}
