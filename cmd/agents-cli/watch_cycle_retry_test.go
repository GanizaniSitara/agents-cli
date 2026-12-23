//go:build windows

package main

import "testing"

func TestAttentionCycleWrapsAfterLastTabFailsFromVibe(t *testing.T) {
	var rows []watchEntry
	for _, tool := range []string{"claude", "vibe", "codex"} {
		pid := uint32(len(rows) + 1)
		rows = append(rows, watchEntry{Sample: watchSample{Session: Session{PID: pid, Tool: tool, State: "idle"}, HWND: uintptr(pid)}})
	}
	frame := newWatchPanelFrame(rows, nil, 0, len(rows), false)
	var c watchAttentionCycle
	for active, want := range []uint32{1, 2, 3} {
		p, ok := c.next(frame, "", uint32(active), uintptr(active))
		if !ok || p.Row.Sample.PID != want {
			t.Fatalf("active %d: want %d", active, want)
		}
	}
	// The third target is a missing Terminal tab. Vibe still has focus.
	p, ok := c.nextAfterFailure(frame, "", 2, 2)
	if !ok || p.Row.Sample.PID != 1 {
		t.Fatal("did not wrap to reachable first row")
	}
	if _, ok = c.nextAfterFailure(frame, "", 2, 2); ok {
		t.Fatal("retried a failed or active row")
	}
}
