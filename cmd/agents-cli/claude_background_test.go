//go:build windows

package main

import (
	"strings"
	"testing"
	"time"
)

// Screens captured live on 2026-12-27 with `agents-cli tail <pid>` (read-only)
// from running Claude windows; done lines as recorded by the watcher's own
// events.jsonl. Session names, user names, paths and hostnames are removed;
// layout, glyphs and wording are as captured.

const claudeTestRule = "────────────────────────────────────────────────SESSION ─"
const claudeTestRuleBottom = "─────────────────────────────────────────────────────────"

// claudeTestScreen wraps output lines in the composer frame and status line
// the live screens showed. footer "" cuts the status footer off.
func claudeTestScreen(output []string, draft, footer string) []string {
	lines := append([]string{}, output...)
	lines = append(lines,
		"",
		claudeTestRule,
		"❯ "+draft,
		claudeTestRuleBottom,
		"  user | Opus | ctx 56% left",
	)
	if footer != "" {
		lines = append(lines, footer)
	}
	return lines
}

// A live "running ... hook" spinner, with and without the status footer.
func hookSpinnerScreen(hook string, footer bool) []string {
	f := ""
	if footer {
		f = "  ⏵⏵ auto mode on · 1 shell · esc to interrupt · ← 13 agents · ↓ to manage"
	}
	return claudeTestScreen([]string{
		"● Running a shell command",
		"  ⎿  $ a shell command",
		"     (ctrl+b to run in background)",
		"",
		"✽ Hatching… (running " + hook + " · 4m 6s · ↓ 7.1k tokens)",
	}, "", f)
}

// A normal spinner with the footer cut off.
func normalSpinnerNoFooterScreen() []string {
	return claudeTestScreen([]string{
		"✶ Cooking… (1m 42s · ↓ 2.8k tokens)",
	}, "", "")
}

// Turn ended with a shell still running (captured live; the watcher read it
// as idle and raised a stop).
func shellStillRunningScreen() []string {
	return claudeTestScreen([]string{
		"● The backup is still running, 380 GB copied so far, so the other work is still waiting. Nothing needs you right now.",
		"",
		"✻ Sautéed for 25s · done 11:41 · 1 shell still running",
	}, "show the result when ready", "  ⏵⏵ auto mode on · 1 shell · ← 13 agents · ↓ to manage")
}

// Turn ended with a monitor still running; footer carries no work segment
// (the cut-off footer shape), so only the done line is evidence. The composer
// is empty, so the screen must stay rename-ready.
func monitorStillRunningScreen() []string {
	return claudeTestScreen([]string{
		"● Checked the queue; the monitor keeps running on its own.",
		"",
		"✻ Churned for 20s · done 11:22 · 1 monitor still running",
	}, "", "  ⏵⏵ auto mode on · ← 13 agents · ↓ to manage")
}

// Combined plural marker and the matching live footer.
func combinedStillRunningScreen() []string {
	return claudeTestScreen([]string{
		"● Both agents are still running their checks.",
		"",
		"✻ Sautéed for 10m 10s · done 11:37 · 2 shells, 1 monitor still running",
	}, "check on both again", "  ⏵⏵ auto mode on · 3 shells, 1 monitor · ← 13 agents · ↓ to manage")
}

// After /compact the done line is gone; the footer work segment and the
// "still running in background" task lines are what remains (captured live;
// the watcher recorded a stop on this screen).
func footerOnlyBackgroundScreen() []string {
	return claudeTestScreen([]string{
		"● Task \"a long performance counter command\" still running in",
		"  background",
		"● Task \"another counter command\" still running in background",
		"  ⎿  Skills restored (one, two)",
	}, "", "  ⏵⏵ auto mode on · 3 shells, 1 monitor · ← 13 agents · ↓ to manage")
}

// Plain finish: done line with no marker, footer with no work segment.
func plainDoneScreen() []string {
	return claudeTestScreen([]string{
		"❯ a plain question",
		"● A plain answer with nothing left running.",
		"",
		"✻ Cogitated for 4s · done 11:42",
	}, "", "  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← 13 agents")
}

// Plain finish where the done line has scrolled off.
func plainFinishedScreen() []string {
	return claudeTestScreen([]string{
		"❯ /compact merge and install",
		"  ⎿  Compacted (ctrl+o to see full summary)",
		"  ⎿  Skills restored (one, two)",
	}, "", "  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← 13 agents")
}

// Background work continues, but the final message asks the owner a question.
func questionWithBackgroundScreen() []string {
	return claudeTestScreen([]string{
		"● Shall I close the app and install this version so you can try it on your own photos?",
		"",
		"✻ Worked for 16s · done 11:42 · 1 shell still running",
	}, "", "  ⏵⏵ auto mode on · 1 shell · ← 13 agents · ↓ to manage")
}

// Background work continues and the final lines carry the OWNER: marker.
func ownerMarkerWithBackgroundScreen() []string {
	return claudeTestScreen([]string{
		"● Ready when you are.",
		"OWNER: confirm before anything goes live",
		"",
		"✻ Baked for 8s · done 19:23 · 1 monitor still running",
	}, "", "  ⏵⏵ auto mode on · 1 monitor · ← 13 agents · ↓ to manage")
}

// claudeTestSample builds the sample the watcher would build for these lines:
// state from the screen heuristic, phase from watchPhase, Ask/Owner markers.
func claudeTestSample(pid uint32, lines []string) watchSample {
	state := guessState("claude", lines)
	phase, reason := watchPhase("claude", lines, state)
	return watchSample{
		Session: Session{PID: pid, Tool: "claude", Started: "2026-12-27T08:00:00Z", State: state},
		Phase:   phase,
		Reason:  reason,
		Ask:     feedAsk(lines),
		Owner:   feedOwnerMarker(lines),
		HWND:    1,
	}
}

func TestClaudeHookSpinnerBusyPattern(t *testing.T) {
	for _, hook := range []string{"PreToolUse hook", "Stop hook"} {
		line := "✽ Hatching… (running " + hook + " · 4m 6s · ↓ 7.1k tokens)"
		if !spinnerRe.MatchString(line) {
			t.Errorf("spinnerRe does not match %q", line)
		}
	}
	// With the footer the old pattern already matched through
	// "esc to interrupt"; that must keep working.
	if got := guessState("claude", hookSpinnerScreen("PreToolUse hook", true)); got != "busy" {
		t.Errorf("hook spinner with footer = %q, want busy", got)
	}
	// Without the footer a working session must not read as idle.
	for _, hook := range []string{"PreToolUse hook", "Stop hook"} {
		if got := guessState("claude", hookSpinnerScreen(hook, false)); got != "busy" {
			t.Errorf("hook spinner %q without footer = %q, want busy", hook, got)
		}
	}
}

func TestClaudeNormalSpinnerStillBusy(t *testing.T) {
	if got := guessState("claude", normalSpinnerNoFooterScreen()); got != "busy" {
		t.Errorf("normal spinner without footer = %q, want busy", got)
	}
}

// Background screens keep state "idle" for every guessState caller (rename,
// send verification read it as "the composer can take input"); only the
// watcher phase marks them, with the still-running marker as the reason.
func TestClaudeBackgroundScreensStayIdleForCallers(t *testing.T) {
	screens := map[string][]string{
		"shell still running":   shellStillRunningScreen(),
		"monitor still running": monitorStillRunningScreen(),
		"combined marker":       combinedStillRunningScreen(),
		"footer only":           footerOnlyBackgroundScreen(),
	}
	for name, lines := range screens {
		if got := guessState("claude", lines); got != "idle" {
			t.Errorf("%s: guessState = %q, want idle", name, got)
		}
		if got := claudeState(lines); got != "idle" {
			t.Errorf("%s: claudeState = %q, want idle", name, got)
		}
		if got := watchRenameState("claude", lines); got != "idle" {
			t.Errorf("%s: watchRenameState = %q, want idle", name, got)
		}
		state := guessState("claude", lines)
		phase, reason := watchPhase("claude", lines, state)
		want := "finished"
		if name == "footer only" {
			want = "background"
		}
		if phase != want {
			t.Errorf("%s: phase = %q, want %s", name, phase, want)
		}
		if !strings.Contains(reason, "still running") {
			t.Errorf("%s: reason = %q, want the still-running marker", name, reason)
		}
		if feedAsk(lines) || feedOwnerMarker(lines) {
			t.Errorf("%s: unexpected Ask/Owner marker", name)
		}
	}
	// An empty-composer background screen is rename-ready.
	if !watchRenameComposerEmpty("claude", monitorStillRunningScreen()) {
		t.Error("background screen with empty composer is not rename-ready")
	}
}

func TestClaudePlainFinishedStaysIdle(t *testing.T) {
	for name, lines := range map[string][]string{
		"plain done line":   plainDoneScreen(),
		"done scrolled off": plainFinishedScreen(),
	} {
		if got := guessState("claude", lines); got != "idle" {
			t.Errorf("%s: state = %q, want idle", name, got)
		}
		if phase, _ := watchPhase("claude", lines, "idle"); phase == "background" {
			t.Errorf("%s: phase = background, want a normal idle phase", name)
		}
	}
}

func TestClaudeBackgroundQuestionStillAlerts(t *testing.T) {
	// A final message that asks the owner something must not take the
	// background phase: it stays a normal stop that alerts.
	lines := questionWithBackgroundScreen()
	if !feedAsk(lines) {
		t.Fatal("question screen: feedAsk = false, want true")
	}
	if got := guessState("claude", lines); got != "idle" {
		t.Errorf("question with background work: state = %q, want idle", got)
	}
	if phase, _ := watchPhase("claude", lines, "idle"); phase == "background" {
		t.Error("question with background work took the background phase; it must stay a normal stop")
	}
	owner := ownerMarkerWithBackgroundScreen()
	if !feedOwnerMarker(owner) {
		t.Fatal("owner screen: feedOwnerMarker = false, want true")
	}
	if got := guessState("claude", owner); got != "idle" {
		t.Errorf("OWNER marker with background work: state = %q, want idle", got)
	}
	if phase, _ := watchPhase("claude", owner, "idle"); phase == "background" {
		t.Error("OWNER marker with background work took the background phase; it must stay a normal stop")
	}
}

func TestWatchBackgroundWorkIsNotAStop(t *testing.T) {
	tr := newWatchTracker(time.Second)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	busy := claudeTestSample(4242, hookSpinnerScreen("PreToolUse hook", true))
	if busy.State != "busy" {
		t.Fatalf("busy screen state = %q", busy.State)
	}
	if notify := tr.observe(busy, now); notify {
		t.Fatal("busy sample notified")
	}
	bg := claudeTestSample(4242, footerOnlyBackgroundScreen())
	if bg.State != "idle" || bg.Phase != "background" {
		t.Fatalf("background sample = state %q phase %q, want idle/background", bg.State, bg.Phase)
	}
	if notify := tr.observe(bg, now.Add(2*time.Second)); notify {
		t.Fatal("background work raised a stop notification")
	}
	e := tr.entries[4242]
	if e.Stopped || e.Attention {
		t.Fatal("background work marked stopped or attention")
	}
	// The screen stays stable well past the debounce window: still no stop.
	if notify := tr.observe(bg, now.Add(30*time.Second)); notify {
		t.Fatal("stable background work raised a stop notification")
	}
	if e.Stopped || e.Attention {
		t.Fatal("stable background work became a stop after the debounce window")
	}
	// The session resumes by itself: back to busy with no feed transition.
	if notify := tr.observe(busy, now.Add(31*time.Second)); notify {
		t.Fatal("resume notified")
	}
	if tr.entries[4242].Transition != "" {
		t.Fatalf("resume transition = %q, want none (no stop was raised)", tr.entries[4242].Transition)
	}
	// Background again, then a later genuine finish must still alert.
	tr.observe(bg, now.Add(32*time.Second))
	done := claudeTestSample(4242, plainDoneScreen())
	if done.State != "idle" || done.Phase == "background" {
		t.Fatalf("genuine finish sample = state %q phase %q, want idle with a normal phase", done.State, done.Phase)
	}
	if notify := tr.observe(done, now.Add(33*time.Second)); notify {
		t.Fatal("first genuine-idle sample must only arm the debounce")
	}
	if notify := tr.observe(done, now.Add(35*time.Second)); !notify {
		t.Fatal("genuine finish after background work must alert")
	}
	e = tr.entries[4242]
	if !e.Stopped || !e.Attention {
		t.Fatal("genuine finish after background work not marked stopped/attention")
	}
}

func TestWatchBackgroundQuestionStillAlerts(t *testing.T) {
	tr := newWatchTracker(time.Second)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	tr.observe(claudeTestSample(4242, hookSpinnerScreen("PreToolUse hook", true)), now)
	q := claudeTestSample(4242, questionWithBackgroundScreen())
	if q.State != "idle" || !q.Ask {
		t.Fatalf("question sample = state %q ask %v, want idle+ask", q.State, q.Ask)
	}
	if q.Phase == "background" {
		t.Fatalf("question sample took the background phase %q; it must stay a normal stop", q.Phase)
	}
	if notify := tr.observe(q, now.Add(2*time.Second)); notify {
		t.Fatal("first idle sample must only arm the debounce")
	}
	if notify := tr.observe(q, now.Add(4*time.Second)); !notify {
		t.Fatal("question with background work must still alert after the debounce")
	}
	e := tr.entries[4242]
	if !e.Stopped || !e.Attention {
		t.Fatal("question stop not marked stopped/attention")
	}
}

func TestWatchPlainFinishedStillAlerts(t *testing.T) {
	tr := newWatchTracker(time.Second)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	tr.observe(claudeTestSample(4242, hookSpinnerScreen("PreToolUse hook", true)), now)
	done := claudeTestSample(4242, plainDoneScreen())
	if done.State != "idle" {
		t.Fatalf("plain done state = %q, want idle", done.State)
	}
	tr.observe(done, now.Add(2*time.Second))
	if notify := tr.observe(done, now.Add(4*time.Second)); !notify {
		t.Fatal("plain finish must still notify like before")
	}
}

// Background rows count and sort as working rows in the panel layout.
func TestWatchPanelLayoutBackgroundCountsAsWorking(t *testing.T) {
	desktops := []watchDesktop{{ID: "d1", Name: "One"}, {ID: "d2", Name: "Two"}}
	bg := watchEntry{Sample: watchSample{
		Session:   Session{PID: 101, Tool: "claude", State: "idle"},
		Phase:     "background",
		Reason:    "1 shell still running",
		DesktopID: "d2",
		HWND:      11,
	}}
	work := watchEntry{Sample: watchSample{
		Session:   Session{PID: 102, Tool: "claude", State: "busy"},
		Phase:     "working",
		DesktopID: "d2",
		HWND:      12,
	}}
	// Other-desktop rows are counted in that desktop's summary even when the
	// desktop is not included in the view.
	_, summaries := watchPanelLayout([]watchEntry{bg, work}, "d1", desktops, map[string]bool{})
	var d2 string
	for _, s := range summaries {
		if s.DesktopID == "d2" {
			d2 = s.Text
		}
	}
	if !strings.Contains(d2, "0 stopped | 2 working") {
		t.Errorf("other-desktop summary = %q, want both background and working rows counted as working", d2)
	}
	// Visible rows: background sorts with working rows, behind idle/stopped.
	bgHere := watchEntry{Sample: watchSample{
		Session:   Session{PID: 201, Tool: "claude", State: "idle"},
		Phase:     "background",
		DesktopID: "d1",
		HWND:      21,
	}}
	workHere := watchEntry{Sample: watchSample{
		Session:   Session{PID: 202, Tool: "claude", State: "busy"},
		Phase:     "working",
		DesktopID: "d1",
		HWND:      22,
	}}
	idleHere := watchEntry{Sample: watchSample{
		Session:   Session{PID: 203, Tool: "claude", State: "idle"},
		Phase:     "idle",
		DesktopID: "d1",
		HWND:      23,
	}}
	stoppedHere := watchEntry{Stopped: true, Sample: watchSample{
		Session:   Session{PID: 204, Tool: "claude", State: "idle"},
		Phase:     "idle",
		DesktopID: "d1",
		HWND:      24,
	}}
	rows, _ := watchPanelLayout([]watchEntry{bgHere, stoppedHere, idleHere, workHere}, "d1", desktops, map[string]bool{})
	order := []uint32{}
	for _, r := range rows {
		order = append(order, r.Sample.PID)
	}
	want := []uint32{204, 203, 201, 202} // stopped, idle, then background+working (stable)
	if len(order) != len(want) {
		t.Fatalf("sorted rows = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("sorted rows = %v, want %v (background must sort as working)", order, want)
		}
	}
}
