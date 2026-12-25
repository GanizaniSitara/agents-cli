//go:build windows

package main

import (
	"runtime"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWatchNativeConsoleOwnerAndPointerGuard(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	foreground, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
	var cursor watchPoint
	watchUser.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&cursor)))
	class := windows.StringToUTF16Ptr("STATIC")
	create := func(owner uintptr) uintptr {
		h, _, err := watchUser.NewProc("CreateWindowExW").Call(0x08000080, uintptr(unsafe.Pointer(class)), 0, 0x80000000, 0, 0, 100, 100, owner, 0, 0, 0)
		if h == 0 {
			t.Fatal(err)
		}
		return h
	}
	owner := create(0)
	defer watchUser.NewProc("DestroyWindow").Call(owner)
	console := create(owner)
	defer watchUser.NewProc("DestroyWindow").Call(console)
	got := watchResolveConsole(console, func(h uintptr) bool { return h == owner }, func(h uintptr) uintptr {
		root, _, _ := watchUser.NewProc("GetAncestor").Call(h, 3)
		return root
	}, func(h uintptr) string {
		if h == owner {
			return "CASCADIA_HOSTING_WINDOW_CLASS"
		}
		return "ConsoleWindowClass"
	})
	if got != owner {
		t.Fatal("native root-owner chain did not resolve presentation")
	}
	if watchMovePointer(watchSample{HWND: owner}) {
		t.Fatal("pointer moved for a background/invalid target")
	}
	after, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
	var point watchPoint
	watchUser.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&point)))
	if after != foreground || point != cursor {
		t.Fatal("hidden owner test changed focus or pointer")
	}
}

func TestWatchConsolePresentationOwnership(t *testing.T) {
	visible := map[uintptr]bool{1: true, 3: true}
	owners := map[uintptr]uintptr{1: 1, 2: 3, 4: 5, 6: 3}
	classes := map[uintptr]string{3: "CASCADIA_HOSTING_WINDOW_CLASS", 5: "OtherApp"}
	for hwnd, want := range map[uintptr]uintptr{0: 0, 1: 1, 2: 3, 4: 0, 6: 3} {
		got := watchResolveConsole(hwnd, func(h uintptr) bool { return visible[h] }, func(h uintptr) uintptr { return owners[h] }, func(h uintptr) string { return classes[h] })
		if got != want {
			t.Fatalf("console %d mapped to %d, want %d", hwnd, got, want)
		}
	}
	visible[3] = false
	if got := watchResolveConsole(2, func(h uintptr) bool { return visible[h] }, func(h uintptr) uintptr { return owners[h] }, func(h uintptr) string { return classes[h] }); got != 0 {
		t.Fatal("unavailable Terminal presentation accepted")
	}
}

func TestWatchTerminalTabUniqueCurrentTitle(t *testing.T) {
	for _, test := range []struct {
		title   string
		names   []string
		index   int
		problem string
	}{
		{"MY-001", []string{"OTHER", "MY-001"}, 1, ""},
		{"MY-001", []string{"MY-001", "OTHER"}, 0, ""},
		{"MY-001", []string{"MY-001", "MY-001"}, -1, "terminal-tab-ambiguous"},
		{"MY-001", []string{"MY-001 extra", "my-001"}, -1, "terminal-tab-not-found"},
		{"MY-001", []string{"renamed by user"}, -1, "terminal-tab-not-found"},
		{"", []string{""}, -1, "terminal-tab-title-empty"},
		{"MY-001", nil, -1, "terminal-tab-not-found"},
	} {
		index, problem := watchTerminalTabIndex(test.title, test.names)
		if index != test.index || problem != test.problem {
			t.Fatalf("%q in %q: %d / %s", test.title, test.names, index, problem)
		}
	}
}

func TestWatchTerminalSelectTabFallbacks(t *testing.T) {
	tests := []struct {
		name         string
		consoleTitle string
		sample       watchSample
		tabs         []string
		wantIndex    int
		wantProblem  string
	}{
		{
			name:         "exact console title match",
			consoleTitle: "Task alpha",
			sample:       watchSample{Session: Session{Tool: "codex", Title: "Other", Name: "CODEX2"}},
			tabs:         []string{"Shell", "Task alpha"},
			wantIndex:    1,
		},
		{
			name:         "renamed tab matched by saved name for codex",
			consoleTitle: "Find and reorder items",
			sample:       watchSample{Session: Session{Tool: "codex", Title: "Find and reorder items", Name: "CODEX2"}},
			tabs:         []string{"Shell", "CODEX2"},
			wantIndex:    1,
		},
		{
			name:         "renamed tab matched by saved name for vibe",
			consoleTitle: ">> Next unclaimed task",
			sample:       watchSample{Session: Session{Tool: "vibe", Title: "Next unclaimed task", Name: "VIBE2"}},
			tabs:         []string{"VIBE2", "Other"},
			wantIndex:    0,
		},
		{
			name:         "comparable title strips vibe and spinner prefixes",
			consoleTitle: ">> Next unclaimed task",
			sample:       watchSample{Session: Session{Tool: "vibe", Title: "? Next unclaimed task"}},
			tabs:         []string{"Shell", "Next unclaimed task"},
			wantIndex:    1,
		},
		{
			name:         "single tab verified owner succeeds even with custom tab title",
			consoleTitle: "Find and reorder items",
			sample:       watchSample{Session: Session{Tool: "codex", Title: "Find and reorder items"}},
			tabs:         []string{"Renamed Tab"},
			wantIndex:    0,
		},
		{
			name:         "saved tab name matches after console title drifts",
			consoleTitle: "Updated topic",
			sample:       watchSample{Session: Session{Tool: "vibe", Title: "Updated topic"}, TerminalTabName: "Pinned Tab"},
			tabs:         []string{"Shell", "Pinned Tab"},
			wantIndex:    1,
		},
		{
			name:         "saved tab index resolves renamed multi-tab session",
			consoleTitle: "Updated topic",
			sample:       watchSample{Session: Session{Tool: "codex", Title: "Updated topic"}, TerminalTabIndex: 2},
			tabs:         []string{"Tab A", "Manual Rename"},
			wantIndex:    1,
		},
		{
			name:         "saved tab index disambiguates duplicate tab titles",
			consoleTitle: "codex",
			sample:       watchSample{Session: Session{Tool: "codex", Title: "codex"}, TerminalTabIndex: 2, TerminalTabCount: 2},
			tabs:         []string{"codex", "codex"},
			wantIndex:    1,
		},
		{
			name:         "stale tab index does not select unrelated tab when duplicates exist",
			consoleTitle: "codex",
			sample:       watchSample{Session: Session{Tool: "codex", Title: "codex"}, TerminalTabIndex: 2, TerminalTabCount: 3},
			tabs:         []string{"codex", "PowerShell", "codex"},
			wantIndex:    -1,
			wantProblem:  "terminal-tab-ambiguous",
		},
		{
			name:         "tab index disambiguates matching duplicate when tab count matches",
			consoleTitle: "codex",
			sample:       watchSample{Session: Session{Tool: "codex", Title: "codex"}, TerminalTabIndex: 3, TerminalTabCount: 3},
			tabs:         []string{"codex", "PowerShell", "codex"},
			wantIndex:    2,
		},
		{
			name:         "tab close shift invalidates saved tab index",
			consoleTitle: "Updated topic",
			sample:       watchSample{Session: Session{Tool: "codex", Title: "Updated topic"}, TerminalTabIndex: 2, TerminalTabCount: 3, TerminalTabName: "CustomCodex"},
			tabs:         []string{"RenamedCodex", "OtherVibe"},
			wantIndex:    -1,
			wantProblem:  "terminal-tab-not-found",
		},
		{
			name:         "launcher task slug matches tab title",
			consoleTitle: "Updated topic",
			sample:       watchSample{Session: Session{Tool: "codex", Title: "Updated topic", Task: "WORK-123 Full title"}},
			tabs:         []string{"Shell", "WORK-123 Full title"},
			wantIndex:    1,
		},
		{
			name:         "out of range saved tab index fails closed",
			consoleTitle: "Updated topic",
			sample:       watchSample{Session: Session{Tool: "codex", Title: "Updated topic"}, TerminalTabIndex: 5},
			tabs:         []string{"Tab A", "Tab B"},
			wantIndex:    -1,
			wantProblem:  "terminal-tab-not-found",
		},
		{
			name:         "ambiguous duplicate titles without saved index reports ambiguous",
			consoleTitle: "codex",
			sample:       watchSample{Session: Session{Tool: "codex", Title: "codex"}},
			tabs:         []string{"codex", "codex"},
			wantIndex:    -1,
			wantProblem:  "terminal-tab-ambiguous",
		},
		{
			name:         "multi-tab mismatch without fallbacks reports not found",
			consoleTitle: "Task alpha",
			sample:       watchSample{Session: Session{Tool: "vibe", Title: "Task alpha"}},
			tabs:         []string{"Tab A", "Tab B"},
			wantIndex:    -1,
			wantProblem:  "terminal-tab-not-found",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			idx, problem := watchTerminalSelectTabIndex(tc.consoleTitle, tc.sample, tc.tabs)
			if idx != tc.wantIndex || problem != tc.wantProblem {
				t.Fatalf("got (%d, %q), want (%d, %q)", idx, problem, tc.wantIndex, tc.wantProblem)
			}
		})
	}
}

func TestWatchTerminalFallbackEligibilityAndMemory(t *testing.T) {
	for _, problem := range []string{
		"terminal-tab-not-found",
		"terminal-tab-ambiguous",
		"terminal-tab-timeout",
		"terminal-tab-title-empty",
		"terminal-accessibility-unavailable",
		"terminal-helper-failed",
	} {
		if !watchTerminalFallbackEligible(problem) {
			t.Fatalf("%s should allow verified-HWND fallback", problem)
		}
	}
	for _, problem := range []string{
		"",
		"terminal-console-changed",
		"terminal-tab-changed",
		"terminal-tab-selection-failed",
		"terminal-tab-selection-unconfirmed",
	} {
		if watchTerminalFallbackEligible(problem) {
			t.Fatalf("%s must not fall back to activating a stale window", problem)
		}
	}

	w := newWatchTracker(time.Second)
	now := time.Now()
	s := watchSample{
		Session:     Session{PID: 42, AgentPID: 43, Tool: "codex", State: "idle", Started: "s1"},
		HWND:        100,
		RootStarted: "r1",
		DesktopID:   "d1",
	}
	w.observe(s, now)
	w.rememberTerminalTab(s, 2, 3, "CODEX2")
	// Subsequent worker samples do not run UIA and omit tab metadata.
	s.Title = "Find and reorder items"
	w.observe(s, now.Add(time.Second))
	got := w.entries[42].Sample
	if got.TerminalTabIndex != 2 || got.TerminalTabCount != 3 || got.TerminalTabName != "CODEX2" {
		t.Fatalf("lost remembered terminal tab across observe: %+v", got)
	}
	// Replacing the HWND clears the remembered tab metadata.
	s.HWND = 200
	w.observe(s, now.Add(2*time.Second))
	got = w.entries[42].Sample
	if got.TerminalTabIndex != 0 || got.TerminalTabCount != 0 || got.TerminalTabName != "" {
		t.Fatalf("retained stale terminal tab after HWND change: %+v", got)
	}

	// Foreground identification should recognize uniquely named/remembered Terminal tabs
	// so Ctrl+Win+Z can rotate away from a renamed tab without guessing unknown captions.
	rows := []watchEntry{
		{Sample: watchSample{Session: Session{PID: 1, Title: "Find and reorder items", Name: "CODEX2"}, HWND: 10, TerminalTabName: "CODEX2"}},
		{Sample: watchSample{Session: Session{PID: 2, Title: "Next unclaimed task"}, HWND: 10}},
	}
	if r, ok := watchForegroundSession(rows, 10, "CODEX2", true); !ok || r.Sample.PID != 1 {
		t.Fatalf("renamed Terminal foreground tab not identified: ok=%v row=%+v", ok, r)
	}
	if _, ok := watchForegroundSession(rows, 10, "Unknown Tab", true); ok {
		t.Fatal("unknown Terminal caption falsely matched")
	}
}
