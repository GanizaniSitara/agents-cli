//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWatchRenderKeyTracksTargetAndLabel(t *testing.T) {
	row := watchEntry{Sample: watchSample{Session: Session{PID: 10, Name: "Alpha", Title: "Alpha", State: "prompt"}, HWND: 100}}
	key := func(r watchEntry) string { return watchPanelRenderKey([]watchEntry{r}, nil, 0, 6, "one", 1, 0, 10) }
	for _, field := range []string{"name", "title", "hwnd", "started", "reason"} {
		changed := row
		switch field {
		case "name":
			changed.Sample.Name = "Beta"
		case "title":
			changed.Sample.Title = "Beta"
		case "hwnd":
			changed.Sample.HWND = 200
		case "started":
			changed.Sample.Started = "new process"
		case "reason":
			changed.Sample.Reason = "approval required"
		}
		if key(changed) == key(row) {
			t.Errorf("changed %s can replace click target without repainting", field)
		}
	}
}

func TestCompactPanelUsesVisibleRowBoundaries(t *testing.T) {
	frame := newWatchPanelFrame(make([]watchEntry, 4), []watchPanelSummary{{}}, 1, 3, false)
	frame.Compact = true
	for i := 0; i < 3; i++ {
		for _, y := range []int{34 + 36*i, 34 + 36*i + 35} {
			if p := frame.hit(340, y); p.Kind != "row" || p.RowIndex != 1+i {
				t.Fatal(y, p)
			}
		}
	}
	if p := frame.hit(20, 34+3*36); p.Kind != "summary" {
		t.Fatal(p)
	}
	if watchPanelCapacity(600, 1, 36) <= watchPanelCapacity(600, 1, 56) {
		t.Fatal("compact capacity")
	}
}

func TestWatchRenderKeyIgnoresScreenAnimation(t *testing.T) {
	row := watchEntry{Sample: watchSample{Session: Session{PID: 1, State: "busy"}, Signature: "spinner-one"}}
	before := watchPanelRenderKey([]watchEntry{row}, nil, 0, 6, "one", 0, 0, 10)
	row.Sample.Signature = "spinner-two"
	row.Sample.MasterPrompt = "changed permission fingerprint"
	row.Sample.MasterCompletion = "changed stop marker"
	row.Sample.MasterLines = []string{"new transcript text"}
	if watchPanelRenderKey([]watchEntry{row}, nil, 0, 6, "one", 0, 0, 10) != before {
		t.Fatal("unpainted screen animation triggers panel repaint")
	}
}

func TestWatchClickOwnHiddenWindowsAndFallbackLabel(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var owned []uintptr
	defer func() {
		for _, hwnd := range owned {
			watchUser.NewProc("DestroyWindow").Call(hwnd)
		}
	}()
	foreground, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
	create := func(title string) uintptr {
		t.Helper()
		hwnd, _, err := watchUser.NewProc("CreateWindowExW").Call(0x08000080, uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("STATIC"))), uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(title))), 0x80000000, 0, 0, 20, 20, 0, 0, 0, 0)
		if hwnd == 0 {
			t.Fatal(err)
		}
		owned = append(owned, hwnd)
		if visible, _, _ := watchUser.NewProc("IsWindowVisible").Call(hwnd); visible != 0 {
			t.Fatal("disposable test window became visible")
		}
		return hwnd
	}
	alpha, beta := create("TECH-264 disposable Alpha"), create("TECH-264 disposable Beta")
	pid := uint32(os.Getpid())
	started := startTime(pid).Format(time.RFC3339Nano)
	s := watchSample{Session: Session{PID: pid, Title: "TECH-264 disposable Alpha", Source: "scan"}, HWND: alpha, RootStarted: started, WindowPID: pid, WindowStarted: started}
	state := watchReadTarget(s)
	if problem := watchTargetProblem(s, state); problem != "" {
		t.Fatal(problem)
	}
	wrong := s
	wrong.HWND = beta
	if watchSameClickSession(s, wrong) || watchReadTarget(wrong).WindowTitle == s.Title {
		t.Fatal("different HWND with same owning process was not distinguished")
	}
	p := newWatchPanelFrame([]watchEntry{{Sample: s}}, nil, 0, 6, false).hit(40, 60)
	p.Time = time.Now()
	p.Trigger = "first-row-shortcut"
	dir := t.TempDir()
	app := &watchApp{dir: dir}
	app.logClick(p, 60, state, "test-no-activation", false, false)
	b, err := os.ReadFile(filepath.Join(dir, "clicks.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var record watchClickRecord
	if err := json.Unmarshal(b, &record); err != nil {
		t.Fatal(err)
	}
	if record.Label != s.Title || record.WindowTitle != s.Title || record.PID != pid || record.HWND != alpha || record.RowIndex != 0 || record.Y != 60 || record.ForegroundAfter != foreground || record.ActivationRequested {
		t.Fatalf("wrong click trace: %+v", record)
	}
	if record.Trigger != p.Trigger {
		t.Fatal("shortcut origin missing from diagnostic record")
	}
	after, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
	if after != foreground {
		t.Fatal("hidden disposable-window checks changed foreground")
	}
}

func TestWatchClickLogRotationIsBounded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "clicks.jsonl")
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), watchClickLogLimit), 0600); err != nil {
		t.Fatal(err)
	}
	if err := watchAppendClick(dir, watchClickRecord{Label: string(bytes.Repeat([]byte("long"), 1000)), Outcome: "rejected"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"clicks.jsonl", "clicks.previous.jsonl"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > watchClickLogLimit {
			t.Fatal("click log grew beyond its bound")
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record watchClickRecord
	if err := json.Unmarshal(b, &record); err != nil {
		t.Fatal(err)
	}
	if len([]rune(record.Label)) > 512 || record.Outcome != "rejected" {
		t.Fatal("bounded record lost its diagnostic fields")
	}
}

func TestWatchPressUsesPaintedRowsThroughPromotionAndResize(t *testing.T) {
	alpha := watchEntry{Sample: watchSample{Session: Session{PID: 1, Name: "Alpha"}, HWND: 11}}
	beta := watchEntry{Sample: watchSample{Session: Session{PID: 2, Name: "Beta"}, HWND: 22}}
	painted := newWatchPanelFrame([]watchEntry{alpha, beta}, nil, 0, 6, false)
	painted.PanelTop = 1056
	press := painted.hit(50, 78)
	// A timer promotes Beta, and bottom anchoring shifts the panel by 56px.
	// The same screen position now has release Y=22 (the header).
	live := []watchEntry{beta, alpha}
	repainted := newWatchPanelFrame(live, nil, 0, 6, false)
	repainted.PanelTop = 1112
	if repainted.hit(50, 78).Row.Sample.PID != 2 {
		t.Fatal("fixture did not promote Beta")
	}
	if !press.Active || press.Kind != "row" || press.Row.Sample.PID != 1 || press.RowIndex != 0 || press.Y != 78 {
		t.Fatal("mouse press did not retain the painted Alpha target")
	}
	live[1].Sample.Name = "replacement"
	if press.Row.Sample.Name != "Alpha" {
		t.Fatal("press aliases mutable row storage")
	}
	if painted.hit(350, 34+2*watchRowHeight+1).Active {
		t.Fatal("empty space became a row")
	}
}

func TestWatchPressDistinguishesSummariesAndScrolledRows(t *testing.T) {
	rows := []watchEntry{{Sample: watchSample{Session: Session{PID: 1}}}, {Sample: watchSample{Session: Session{PID: 2}}}}
	f := newWatchPanelFrame(rows, []watchPanelSummary{{DesktopID: "two", Toggle: true}}, 1, 1, false)
	if p := f.hit(20, 40); p.Row.Sample.PID != 2 || p.RowIndex != 1 {
		t.Fatal("scroll offset ignored")
	}
	if p := f.hit(20, 34+watchRowHeight+5); p.Kind != "summary" || p.Summary.DesktopID != "two" {
		t.Fatal("summary hit could activate a row")
	}
	if p := newWatchPanelFrame(rows, nil, 0, 6, true).hit(20, 40); p.Kind != "menu" {
		t.Fatal("menu became session click")
	}
}

func TestWatchTargetRejectsPIDAndWindowReuse(t *testing.T) {
	root := time.Unix(100, 100)
	owner := time.Unix(90, 200)
	s := watchSample{Session: Session{PID: 1, Title: "Alpha"}, HWND: 11, RootStarted: root.Format(time.RFC3339Nano), WindowPID: 2, WindowStarted: owner.Format(time.RFC3339Nano)}
	state := watchTargetState{Exists: true, RootAlive: true, RootStarted: root, WindowPID: 2, WindowStarted: owner, WindowTitle: "⠂ Alpha"}
	if reason := watchTargetProblem(s, state); reason != "" {
		t.Fatal(reason)
	}
	state.RootStarted = root.Add(100 * time.Millisecond)
	if watchTargetProblem(s, state) == "" {
		t.Fatal("same-second PID reuse accepted")
	}
	state.RootStarted = root
	state.WindowStarted = owner.Add(time.Second)
	if watchTargetProblem(s, state) == "" {
		t.Fatal("reused window owner accepted")
	}
	state.WindowStarted = owner
	state.WindowTitle = "Beta"
	if watchTargetProblem(s, state) != "" {
		t.Fatal("a mutable caption alone must not invalidate an otherwise matching window")
	}
}

func TestWatchActionNoticeCoversActivationFailures(t *testing.T) {
	if got := watchActionNotice(""); got != "" {
		t.Fatalf("empty outcome gave %q", got)
	}
	if got := watchActionNotice("activation-requested"); got != "" {
		t.Fatalf("success outcome gave %q", got)
	}
	if got := watchActionNotice("terminal-selected"); got != "" {
		t.Fatalf("in-flight terminal outcome gave %q", got)
	}
	for _, outcome := range []string{
		"window-closed",
		"root-process-changed",
		"window-owner-changed",
		"session-identity-changed",
		"window-cloaked",
		"window-cloaked-after-move",
		"desktop-move-failed",
		"foreground-disabled",
		"focus-refused",
		"terminal-tab-not-found",
		"terminal-tab-ambiguous",
		"terminal-tab-timeout",
		"terminal-console-changed",
		"summary-not-selectable",
		"release-without-press",
	} {
		if got := watchActionNotice(outcome); got == "" {
			t.Fatalf("outcome %q produced no visible reason", outcome)
		}
	}
}

func TestWatchStoppedIdleAndPostRestartRowsRemainClickable(t *testing.T) {
	now := time.Now()
	root := now.Add(-18 * time.Hour)
	w := newWatchTracker(2 * time.Second)
	s := watchSample{
		Session: Session{
			PID:      21000,
			AgentPID: 21001,
			Tool:     "vibe",
			Title:    "Next unclaimed task",
			State:    "idle",
			Started:  root.Format(time.RFC3339Nano),
		},
		HWND:          9901,
		DesktopID:     "desk-1",
		Desktop:       "Desktop 1",
		Phase:         "idle",
		RootStarted:   root.Format(time.RFC3339Nano),
		WindowPID:     21000,
		WindowStarted: root.Format(time.RFC3339Nano),
	}
	// Become stopped/idle for 17+ hours.
	w.observe(s, now.Add(-17*time.Hour-3*time.Second))
	w.observe(s, now.Add(-17*time.Hour))
	if !w.entries[21000].Stopped {
		t.Fatal("fixture did not settle into stopped state")
	}

	// Verify hit-testing in both normal and compact modes while stopped/idle.
	checkClickable := func(label string) {
		t.Helper()
		rows, summaries := watchPanelLayout(w.panelRows(), "desk-1", []watchDesktop{{ID: "desk-1", Name: "Desktop 1"}}, nil)
		if len(rows) != 1 || rows[0].Sample.PID != 21000 {
			t.Fatalf("%s: row dropped from panel layout: rows=%+v summaries=%+v", label, rows, summaries)
		}
		for _, compact := range []bool{false, true} {
			frame := newWatchPanelFrame(rows, summaries, 0, 10, false)
			frame.Compact = compact
			rowH := panelRowHeight(compact)
			for _, dy := range []int{0, rowH / 2, rowH - 1} {
				p := frame.hit(100, 34+dy)
				if !p.Active || p.Kind != "row" || p.Row.Sample.PID != 21000 || p.RowIndex != 0 {
					t.Fatalf("%s compact=%v dy=%d: bad hit %+v", label, compact, dy, p)
				}
			}
		}
		state := watchTargetState{
			Exists:        true,
			RootAlive:     true,
			RootStarted:   root,
			WindowPID:     21000,
			WindowStarted: root,
			WindowTitle:   "Next unclaimed task",
		}
		if problem := watchTargetProblem(rows[0].Sample, state); problem != "" {
			t.Fatalf("%s: target problem %s", label, problem)
		}
		if !watchSameClickSession(rows[0].Sample, w.entries[21000].Sample) {
			t.Fatalf("%s: click session identity mismatch", label)
		}
	}

	checkClickable("long-idle-stopped")

	// Simulate WR102 heartbeat restart followed by WR108 AttachConsole failures.
	w.unavailable("reader reconnecting; status unavailable", now.Add(-10*time.Minute))
	checkClickable("after-WR102-restart")

	w.entries[21000].unavailable("console read unavailable; retrying", now.Add(-1*time.Minute))
	checkClickable("after-WR108-unavailable")

	// Also exercise activateWatchRow end-to-end on a real hidden window so we
	// confirm stopped/idle and post-WR108 rows actually invoke activation.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hwnd, _, err := watchUser.NewProc("CreateWindowExW").Call(0x08000080, uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("STATIC"))), uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("Disposable Vibe row"))), 0x80000000, 0, 0, 20, 20, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Fatal(err)
	}
	defer watchUser.NewProc("DestroyWindow").Call(hwnd)
	pid := uint32(os.Getpid())
	started := startTime(pid).Format(time.RFC3339Nano)
	liveSample := watchSample{
		Session:       Session{PID: pid, AgentPID: pid, Tool: "vibe", Title: "Disposable Vibe row", State: "idle", Started: started},
		HWND:          hwnd,
		DesktopID:     "desk-1",
		RootStarted:   started,
		WindowPID:     pid,
		WindowStarted: started,
	}
	app := &watchApp{dir: t.TempDir(), tracker: newWatchTracker(time.Second)}
	app.rememberSettings(watchSettings{DisableForeground: true, DisableSelectionBlink: true})
	app.acceptDesktopState(watchBatch{CurrentDesktop: "desk-1", Desktops: []watchDesktop{{ID: "desk-1", Name: "Desktop 1"}}})
	app.tracker.observe(liveSample, now.Add(-17*time.Hour-3*time.Second))
	app.tracker.observe(liveSample, now.Add(-17*time.Hour))
	app.tracker.unavailable("reader reconnecting; status unavailable", now.Add(-10*time.Minute))
	app.tracker.entries[pid].unavailable("console read unavailable; retrying", now.Add(-1*time.Minute))
	rows, _ := watchPanelLayout(app.tracker.panelRows(), "desk-1", []watchDesktop{{ID: "desk-1", Name: "Desktop 1"}}, nil)
	if len(rows) != 1 {
		t.Fatalf("post-WR108 row missing: %+v", rows)
	}
	p := newWatchPanelFrame(rows, nil, 0, 6, false).hit(40, 50)
	p.Time = time.Now()
	if outcome := app.activateWatchRow(p, p.Y, defaultWatchTheme()); outcome != "foreground-disabled" {
		t.Fatalf("post-WR108 row activation rejected unexpectedly: %s", outcome)
	}
	raw, err := os.ReadFile(filepath.Join(app.dir, "clicks.jsonl"))
	if err != nil || !bytes.Contains(raw, []byte(`"outcome":"foreground-disabled"`)) {
		t.Fatalf("post-WR108 click was not logged: err=%v raw=%q", err, string(raw))
	}
}

func TestWatchPanelHeightWithNoticePreservesRowAndSummaryHits(t *testing.T) {
	rows := []watchEntry{{Sample: watchSample{Session: Session{PID: 1}}}, {Sample: watchSample{Session: Session{PID: 2}}}}
	summaries := []watchPanelSummary{{DesktopID: "two", Text: "[ ] Go to Desktop 2", Toggle: true}}
	base := watchPanelHeight(len(rows), len(summaries), panelRowHeight(true), false)
	withNotice := watchPanelHeight(len(rows), len(summaries), panelRowHeight(true), true)
	if withNotice <= base {
		t.Fatalf("notice bar did not add height: base=%d withNotice=%d", base, withNotice)
	}
	f := newWatchPanelFrame(rows, summaries, 0, 6, false)
	f.Compact = true
	if p := f.hit(40, 34+10); p.Kind != "row" || p.RowIndex != 0 {
		t.Fatalf("row 0 hit shifted: %+v", p)
	}
	if p := f.hit(40, 34+36+10); p.Kind != "row" || p.RowIndex != 1 {
		t.Fatalf("row 1 hit shifted: %+v", p)
	}
	if p := f.hit(40, 34+2*36+10); p.Kind != "summary" {
		t.Fatalf("summary hit shifted: %+v", p)
	}
	if p := f.hit(40, int(base)+4); p.Active {
		t.Fatalf("notice bar area falsely matched as interactive target: %+v", p)
	}
}
