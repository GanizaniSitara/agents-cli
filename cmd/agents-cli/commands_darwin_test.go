package main

import (
	"errors"
	"reflect"
	"regexp"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestDetectToolInteractiveSessions(t *testing.T) {
	for cmd, want := range map[string]string{
		"/home/u/.local/bin/claude --name DEMO-1 --dangerously-skip-permissions": "claude",
		"/opt/homebrew/bin/codex -p work --full-auto":                            "codex",
		"/opt/homebrew/bin/agy --model m -i Read DEMO-1":                         "agy",
		"/home/u/venvs/mistral-vibe/bin/vibe-rs --trust":                         "vibe",
		"node /opt/homebrew/bin/copilot --allow-all-tools":                       "copilot",
		"/opt/homebrew/bin/gemini --yolo -i Fix bug":                             "gemini",
		"/home/u/.codex/bin/codex app-server daemon":                             "",
		"/home/u/.local/bin/claude --chrome-native-host":                         "",
		"/home/u/.local/bin/claude -p --model opus hello":                        "",
		"/opt/homebrew/bin/agy -p quick summary":                                 "",
		"/bin/zsh -l":                                                            "",
	} {
		if got := detectTool(cmd); got != want {
			t.Errorf("detectTool(%q) = %q, want %q", cmd, got, want)
		}
	}
}

func TestParseTerminalTabsSkipsDeadTabs(t *testing.T) {
	raw := "153\x1f1\x1f1\x1f/dev/ttys006\x1f0\x1f0,25,800,600\x1f\x1fTerminal\n" +
		"385\x1f1\x1f1\x1f/dev/ttys006\x1f2\x1f100,25,900,600\x1fDEMO-1\x1fDEMO-1"
	tabs := parseTerminalTabs(raw)
	tab, ok := tabs["/dev/ttys006"]
	if len(tabs) != 1 || !ok || tab.WindowID != 385 || !reflect.DeepEqual(tab.Bounds, []int{100, 25, 900, 600}) {
		t.Fatalf("tabs = %+v", tabs)
	}
}

func TestParseTmuxPanes(t *testing.T) {
	panes := parseTmuxPanes("DEMO-1:0.0\tDEMO-1\t%1\t36132\t/dev/ttys006\thost\n")
	if p := panes["/dev/ttys006"]; p.Target != "DEMO-1:0.0" || p.PanePID != 36132 {
		t.Fatalf("panes = %+v", panes)
	}
}

func TestParsePSKeepsCommandSpacing(t *testing.T) {
	procs := parsePS("  101     1   101 S+    0.0 ttys005  /bin/claude --name  \"a b\"\n  102 1 102 Z 0.0 ?? zombie\n")
	if len(procs) != 1 || procs[0].Command != `/bin/claude --name  "a b"` || procs[0].TTY != "ttys005" {
		t.Fatalf("procs = %+v", procs)
	}
}

func TestDiscoverLinksLaunchInfoTerminalAndTmux(t *testing.T) {
	in := discoverInput{
		procs: []rawProc{
			{PID: 1000, PPID: 1, PGID: 1000, Stat: "S", TTY: "ttys005", Command: "/bin/zsh /home/u/tasks/in-progress/DEMO-2-test.launch.command"},
			{PID: 1010, PPID: 1000, PGID: 1010, Stat: "S+", TTY: "ttys005", Command: "/opt/homebrew/bin/claude --name DEMO-2-test"},
			{PID: 1020, PPID: 1010, PGID: 1010, Stat: "S", TTY: "ttys005", Command: "python3 example-stdio-bridge.py"},
			{PID: 2000, PPID: 900, PGID: 2000, Stat: "S+", TTY: "ttys006", Command: "/opt/homebrew/bin/agy -i Read DEMO-1"},
		},
		tabs:  map[string]terminalTab{"/dev/ttys005": {WindowID: 77, TabCount: 1, TTY: "/dev/ttys005", CustomTitle: "DEMO-2", Bounds: []int{10, 25, 900, 700}, ProcessCount: 2}},
		panes: map[string]tmuxPane{"/dev/ttys006": {Target: "DEMO-1:0.0", SessionName: "DEMO-1", PanePID: 2000, TTY: "/dev/ttys006"}},
		infos: []macLaunchInfo{{Slug: "DEMO-2-test", Tool: "claude", PID: 1000}},
		names: map[string]savedName{},
	}
	sessions := discoverSessions(in, true, "", false)
	if len(sessions) != 2 {
		t.Fatalf("sessions = %+v", sessions)
	}
	term, err := resolveSession("DEMO-2", sessions)
	if err != nil || term.PID != 1000 || term.AgentPID != 1010 || *term.WindowID != 77 || term.backend() != "terminal" ||
		term.Kind != "window" || !reflect.DeepEqual(term.Bounds, []int{10, 25, 900, 700}) || term.Source != "launch-info+scan" {
		t.Fatalf("terminal session = %+v, %v", term, err)
	}
	tmux, err := resolveSession("DEMO-1", sessions)
	if err != nil || tmux.TmuxTarget != "DEMO-1:0.0" || tmux.backend() != "tmux" {
		t.Fatalf("tmux session = %+v, %v", tmux, err)
	}
	if s, err := resolveSession("DEMO-1:0.0", sessions); err != nil || s.AgentPID != 2000 {
		t.Fatalf("tmux target ref = %+v, %v", s, err)
	}
	if hasActiveWorkChildren(1010, in.procs) {
		t.Fatal("a resident MCP bridge is not work")
	}
}

func TestDiscoverMarksSelfAndResolvesIt(t *testing.T) {
	in := discoverInput{
		procs: []rawProc{
			{PID: 10, PPID: 1, PGID: 10, TTY: "ttys001", Command: "/bin/claude"},
			{PID: 11, PPID: 10, PGID: 11, TTY: "ttys001", Command: "/bin/zsh -c agents-cli ls"},
			{PID: 20, PPID: 1, PGID: 20, TTY: "ttys002", Command: "/bin/codex"},
		},
		selfPID: 11,
	}
	sessions := discoverSessions(in, true, "", false)
	s, err := resolveSession("self", sessions)
	if err != nil || s.AgentPID != 10 {
		t.Fatalf("self = %+v, %v", s, err)
	}
	if _, err := resolveSession("bin", sessions); err == nil {
		t.Fatal("a substring of two sessions must be ambiguous")
	}
}

func TestActiveBuildChildMarksBusy(t *testing.T) {
	procs := []rawProc{
		{PID: 1010, PPID: 1000, Command: "/opt/homebrew/bin/claude"},
		{PID: 1050, PPID: 1010, Stat: "R+", Command: "xcodebuild test -scheme App", PCPU: 42},
	}
	if !hasActiveWorkChildren(1010, procs) || inferScreenState([]string{"> "}, true) != "busy" {
		t.Fatal("a running build child must mark the session busy")
	}
}

func TestIdlePromptBelowScrolledSpinnerIsIdle(t *testing.T) {
	if got := inferScreenState([]string{"⠋ Working (1s) — esc to interrupt", "HANDOFF_DONE", "> "}, false); got != "idle" {
		t.Fatalf("state = %s", got)
	}
	if got := inferScreenState([]string{"> ", "⠙ Working (2s) — esc to interrupt"}, false); got != "busy" {
		t.Fatalf("state = %s", got)
	}
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time        { return c.t }
func (c *fakeClock) sleep(d time.Duration) { c.t = c.t.Add(d) }
func newFakeClock() *fakeClock             { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }
func noProcs() []rawProc                   { return nil }
func alwaysAlive(int) bool                 { return true }
func screens(frames ...[]string) func() []string {
	i := 0
	return func() []string {
		f := frames[min(i, len(frames)-1)]
		i++
		return f
	}
}

func TestTerminalSendSplitsTextAndEnterAfterEcho(t *testing.T) {
	s := &macSession{PID: 100, AgentPID: 101, Tool: "codex", TTY: "/dev/ttys005", WindowID: new(int)}
	var calls []string
	var slept []time.Duration
	clock := newFakeClock()
	echoed, backend, err := sendToSession(s, "write a handoff note", true, sendDeps{
		doScript: func(tty string, _ *int, payload string) error { calls = append(calls, tty+"|"+payload); return nil },
		read:     screens([]string{"old line"}, []string{"> write a handoff note"}),
		sleep:    func(d time.Duration) { slept = append(slept, d); clock.sleep(d) },
		now:      clock.now,
	})
	if err != nil || !echoed || backend != "terminal" {
		t.Fatalf("echoed=%v backend=%s err=%v", echoed, backend, err)
	}
	if !reflect.DeepEqual(calls, []string{"/dev/ttys005|write a handoff note", "/dev/ttys005|"}) {
		t.Fatalf("calls = %q", calls)
	}
	for _, d := range slept {
		if d == submitFallbackDelay {
			t.Fatal("an echoed send must not wait the fallback delay")
		}
	}
}

func TestTerminalRefusesKeysThatWouldCarryReturn(t *testing.T) {
	s := &macSession{TTY: "/dev/ttys005", WindowID: new(int)}
	_, _, err := sendToSession(s, "draft", false, sendDeps{doScript: func(string, *int, string) error {
		t.Fatal("nothing may be typed")
		return nil
	}})
	if !errors.Is(err, errTerminalNeedsEnter) {
		t.Fatalf("err = %v", err)
	}
}

func TestTmuxSendUsesLiteralTextThenEnterKey(t *testing.T) {
	s := &macSession{PID: 200, AgentPID: 200, Tool: "agy", TTY: "/dev/ttys006", TmuxTarget: "DEMO-1:0.0"}
	var literals, keys []string
	clock := newFakeClock()
	echoed, backend, err := sendToSession(s, "hello tmux", true, sendDeps{
		tmuxLiteral: func(target, text string) error { literals = append(literals, target+"|"+text); return nil },
		tmuxKey:     func(target, key string) error { keys = append(keys, target+"|"+key); return nil },
		read:        screens([]string{"> hello tmux"}),
		sleep:       clock.sleep, now: clock.now,
	})
	if err != nil || !echoed || backend != "tmux" ||
		!reflect.DeepEqual(literals, []string{"DEMO-1:0.0|hello tmux"}) || !reflect.DeepEqual(keys, []string{"DEMO-1:0.0|enter"}) {
		t.Fatalf("echoed=%v backend=%s err=%v literals=%q keys=%q", echoed, backend, err, literals, keys)
	}
}

func TestWaitBusyThenIdle(t *testing.T) {
	s := &macSession{PID: 100, AgentPID: 101, Tool: "codex", TTY: "/dev/ttys001"}
	clock := newFakeClock()
	code, out := waitForSession(s, 2*time.Second, 30*time.Second, time.Second, nil, waitDeps{
		read: screens(
			[]string{"⠋ Working (3s) — esc to interrupt"},
			[]string{"⠙ Working (4s) — esc to interrupt"},
			[]string{"Done. Committed abc123.", "> "},
		),
		alive: alwaysAlive, procs: noProcs, sleep: clock.sleep, now: clock.now,
	})
	if code != 0 || out["status"] != "idle" || out["idle_seconds"].(float64) < 2 {
		t.Fatalf("code=%d out=%v", code, out)
	}
}

func TestWaitMatchAndTimeout(t *testing.T) {
	s := &macSession{PID: 100, AgentPID: 101, Tool: "claude", TTY: "/dev/ttys001"}
	clock := newFakeClock()
	deps := waitDeps{read: screens([]string{"Saved note. HANDOFF_DONE"}), alive: alwaysAlive, procs: noProcs, sleep: clock.sleep, now: clock.now}
	if code, out := waitForSession(s, 20*time.Second, 30*time.Second, time.Second, regexp.MustCompile("HANDOFF_DONE"), deps); code != 0 || out["status"] != "matched" {
		t.Fatalf("code=%d out=%v", code, out)
	}
	deps.read = screens([]string{"⠋ Working (1s)"})
	if code, out := waitForSession(s, time.Second, 5*time.Second, time.Second, nil, deps); code != 124 || out["status"] != "timeout" {
		t.Fatalf("code=%d out=%v", code, out)
	}
}

func testStopDeps(t *testing.T, alive func(int) bool) (stopDeps, *[]string) {
	var kills []string
	clock := newFakeClock()
	return stopDeps{
		procs:   noProcs,
		started: func(int) int64 { return 1_700_000_000 },
		kill: func(pid int, sig syscall.Signal) error {
			kills = append(kills, sig.String()+":"+strconv.Itoa(pid))
			return nil
		},
		alive:       alive,
		closeWindow: func(int) bool { return true },
		sleep:       clock.sleep, now: clock.now,
		stateDir: t.TempDir(), selfPID: 1, selfPGID: 1,
	}, &kills
}

func TestStopPreviewAndConfirmGuards(t *testing.T) {
	wid := 99
	s := &macSession{PID: 500, AgentPID: 501, PGID: 501, Tool: "agy", TTY: "/dev/ttys006", WindowID: &wid}
	deps, kills := testStopDeps(t, alwaysAlive)
	if code, out := stopSession(s, nil, false, deps); code != 0 || out["dry_run"] != true || out["confirm_command"] != "agents-cli stop 500 --confirm 500" {
		t.Fatalf("preview code=%d out=%v", code, out)
	}
	wrong := 999
	if code, _ := stopSession(s, &wrong, false, deps); code != 2 {
		t.Fatalf("wrong confirm code = %d", code)
	}
	s.Self = true
	if code, _ := stopSession(s, &s.PID, false, deps); code != 2 {
		t.Fatalf("self stop code = %d", code)
	}
	if len(*kills) != 0 {
		t.Fatalf("guards must not signal: %v", *kills)
	}
}

func TestStopConfirmedTerminatesClosesAndLogs(t *testing.T) {
	wid := 99
	s := &macSession{PID: 500, AgentPID: 501, PGID: 501, Tool: "agy", TTY: "/dev/ttys006", WindowID: &wid}
	deps, kills := testStopDeps(t, func(int) bool { return false })
	code, out := stopSession(s, &s.PID, true, deps)
	if code != 0 || out["stopped"] != true || out["window_closed"] != true || out["forced_sigkill"] != false {
		t.Fatalf("code=%d out=%v", code, out)
	}
	if len(*kills) == 0 || (*kills)[0] != "terminated:-501" {
		t.Fatalf("kills = %v", *kills)
	}
	if rows := readJSONL(deps.stateDir, "stops.jsonl", 0, 0); len(rows) != 1 || rows[0]["pid"] != float64(500) {
		t.Fatalf("rows = %v", rows)
	}
}

func TestStopEscalatesOnlyForSameGeneration(t *testing.T) {
	s := &macSession{PID: 500, AgentPID: 501, PGID: 501, Tool: "agy"}
	deps, kills := testStopDeps(t, alwaysAlive)
	if code, out := stopSession(s, &s.PID, false, deps); code != 1 || out["forced_sigkill"] != true {
		t.Fatalf("code=%d out=%v", code, out)
	}
	if want := []string{"terminated:-501", "terminated:501", "terminated:500", "killed:-501", "killed:501", "killed:500"}; !reflect.DeepEqual(*kills, want) {
		t.Fatalf("kills = %v", *kills)
	}
	calls := 0
	deps, kills = testStopDeps(t, alwaysAlive)
	deps.started = func(int) int64 { calls++; return int64(1_700_000_000 + 100*calls) } // PID reused
	if _, out := stopSession(s, &s.PID, false, deps); out["forced_sigkill"] != false {
		t.Fatalf("a reused PID must not be killed: %v", *kills)
	}
}
