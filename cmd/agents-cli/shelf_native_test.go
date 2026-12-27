//go:build windows

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const shelfFixtureID = "12345678-1234-5678-1234-123456789abc"

// focusSample is one foreground-window observation. Ownership is decided at
// sample time, while the owning process is alive: a snapshot taken at the end
// of the flow cannot see test processes (or their conhosts) that have already
// exited, which would let a real focus theft pass as an ambient change.
type focusSample struct {
	pid   uint32
	title string
	owned bool
}

// focusSampler records foreground windows during a flow and attributes each
// to the test's own process tree or to unrelated applications. Parent links
// are learned from every snapshot taken, so ownership still resolves through
// parents that have since exited.
type focusSampler struct {
	stopCh      chan struct{}
	once        sync.Once
	mu          sync.Mutex
	roots       map[uint32]bool
	owned       map[uint32]bool
	decided     map[uint32]bool
	ppid        map[uint32]uint32
	names       map[uint32]string
	titles      map[uint32]string
	samples     []focusSample
	lastRefresh time.Time
}

// Lookup seams: variables so a test can inject a scripted desktop and process
// table instead of touching the real session (see
// TestFocusSamplerAttributesExitedTestProcess).
var (
	focusGetForegroundWindow = func() uintptr {
		h, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
		return h
	}
	focusWindowPID   = func(hwnd uintptr) uint32 { return watchWindowPID(hwnd) }
	focusWindowTitle = func(hwnd uintptr) string { return watchWindowTitle(hwnd) }
	focusSnapshot    = func() (procMap, error) { return snapshot() }
)

func newFocusSampler(roots ...uint32) *focusSampler {
	s := &focusSampler{
		stopCh:  make(chan struct{}),
		roots:   map[uint32]bool{uint32(os.Getpid()): true},
		owned:   map[uint32]bool{},
		decided: map[uint32]bool{},
		ppid:    map[uint32]uint32{},
		names:   map[uint32]string{},
		titles:  map[uint32]string{},
	}
	for _, r := range roots {
		if r != 0 {
			s.roots[r] = true
		}
	}
	s.mu.Lock()
	s.refreshLocked()
	s.mu.Unlock()
	return s
}

func startFocusSampler(roots ...uint32) *focusSampler {
	s := newFocusSampler(roots...)
	go func() {
		for {
			select {
			case <-s.stopCh:
				return
			default:
			}
			s.sample()
			time.Sleep(50 * time.Millisecond)
		}
	}()
	return s
}

// addRoot registers another test-owned root process (for example a resumed
// console created mid-flow) and marks its current descendants as owned.
func (s *focusSampler) addRoot(pid uint32) {
	if pid == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roots[pid] = true
	s.owned[pid] = true
	s.refreshLocked()
}

// refreshLocked learns parent links and process names from a fresh snapshot
// and marks every current descendant of the roots as owned. Caller holds mu.
func (s *focusSampler) refreshLocked() {
	m, err := focusSnapshot()
	if err != nil {
		return
	}
	for pid, p := range m {
		s.ppid[pid] = p.PPID
		s.names[pid] = p.Name
	}
	for r := range s.roots {
		s.owned[r] = true
	}
	for changed := true; changed; {
		changed = false
		for pid, parent := range s.ppid {
			if !s.owned[pid] && s.owned[parent] {
				s.owned[pid] = true
				changed = true
			}
		}
	}
	s.lastRefresh = time.Now()
}

// decideLocked reports whether pid belongs to the test tree by walking up the
// learned parent chain to a root. A fresh snapshot first learns the links of
// everything alive right now. Caller holds mu.
func (s *focusSampler) decideLocked(pid uint32) bool {
	if s.owned[pid] || s.roots[pid] {
		return true
	}
	if m, err := focusSnapshot(); err == nil {
		for p, proc := range m {
			s.ppid[p] = proc.PPID
			s.names[p] = proc.Name
		}
	}
	for cur, i := pid, 0; i < 64; i++ {
		if s.roots[cur] || s.owned[cur] {
			return true
		}
		parent, ok := s.ppid[cur]
		if !ok || parent == 0 || parent == cur {
			return false
		}
		cur = parent
	}
	return false
}

func (s *focusSampler) sample() {
	h := focusGetForegroundWindow()
	pid := focusWindowPID(h)
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.lastRefresh) > 500*time.Millisecond {
		s.refreshLocked()
	}
	owned, decided := s.decided[pid]
	if !decided {
		owned = s.decideLocked(pid)
		s.decided[pid] = owned
		if owned {
			s.owned[pid] = true
		}
	}
	title, ok := s.titles[pid]
	if !ok {
		title = focusWindowTitle(h)
		s.titles[pid] = title
	}
	s.samples = append(s.samples, focusSample{pid: pid, title: title, owned: owned})
}

func (s *focusSampler) stopAndSamples() []focusSample {
	s.once.Do(func() { close(s.stopCh) })
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]focusSample(nil), s.samples...)
}

// observe decides ownership for one last window (the flow's final foreground)
// and returns it as a sample. The window's process is alive while it is
// foreground, so the decision uses a current snapshot.
func (s *focusSampler) observe(pid uint32, title string) focusSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	owned, decided := s.decided[pid]
	if !decided {
		owned = s.decideLocked(pid)
		s.decided[pid] = owned
	}
	return focusSample{pid: pid, title: title, owned: owned}
}

// ancestry describes a PID's learned process chain for failure messages.
func (s *focusSampler) ancestry(pid uint32) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var parts []string
	for cur, i := pid, 0; i < 8 && cur != 0; i++ {
		parts = append(parts, fmt.Sprintf("%d(%s)", cur, s.names[cur]))
		parent, ok := s.ppid[cur]
		if !ok {
			break
		}
		cur = parent
	}
	return strings.Join(parts, " <- ")
}

func (s *focusSampler) processName(pid uint32) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.names[pid]
}

// focusStealSamples returns the samples whose window belonged to the test's
// own process tree, deduplicated by PID.
func focusStealSamples(samples []focusSample) []focusSample {
	var steals []focusSample
	seen := map[uint32]bool{}
	for _, sample := range samples {
		if sample.owned && !seen[sample.pid] {
			seen[sample.pid] = true
			steals = append(steals, sample)
		}
	}
	return steals
}

// checkFocusUnstolen fails if any foreground window observed during the flow
// (sampled plus the final one) belonged to the test's own processes. Focus
// changes to unrelated applications are logged, not failed: on a shared
// desktop the owner or another session can focus a window mid-flow, which
// endpoint-equality assertions misattribute to the flow under test.
func checkFocusUnstolen(t *testing.T, samples *focusSampler, foreground, after uintptr) {
	t.Helper()
	all := append(samples.stopAndSamples(), samples.observe(focusWindowPID(after), focusWindowTitle(after)))
	steals := focusStealSamples(all)
	if len(steals) != 0 {
		var details []string
		for _, steal := range steals {
			details = append(details, fmt.Sprintf("pid=%d name=%s title=%q ancestry=%s",
				steal.pid, samples.processName(steal.pid), steal.title, samples.ancestry(steal.pid)))
		}
		t.Fatalf("flow activated its own window (%s): before hwnd=%v title=%q pid=%d, after hwnd=%v title=%q pid=%d",
			strings.Join(details, "; "), foreground, focusWindowTitle(foreground), focusWindowPID(foreground),
			after, focusWindowTitle(after), focusWindowPID(after))
	}
	if after != foreground {
		t.Logf("ambient focus change during flow (before %q pid %d, after %q pid %d); no test-owned window was foreground",
			focusWindowTitle(foreground), focusWindowPID(foreground), focusWindowTitle(after), focusWindowPID(after))
	}
}

// TestFocusSamplerAttributesExitedTestProcess proves the attribution logic
// with an injected desktop: a test-owned process that held the foreground
// window and has since exited must still be detected as a theft, while an
// unrelated process must pass. No real window or process is touched.
func TestFocusSamplerAttributesExitedTestProcess(t *testing.T) {
	self := uint32(os.Getpid())
	const (
		fixturePID  = 4242 // sampled while alive, then exits
		exitedPID   = 4243 // link learned while alive, exits before being sampled
		strangerPID = 9001 // unrelated application
	)
	const (
		fixtureHwnd  = uintptr(101)
		exitedHwnd   = uintptr(102)
		strangerHwnd = uintptr(202)
	)

	alive := procMap{
		self:        {PID: self, PPID: 4, Name: "agents-cli.test.exe"},
		fixturePID:  {PID: fixturePID, PPID: self, Name: "fixture.exe"},
		exitedPID:   {PID: exitedPID, PPID: self, Name: "fixture-helper.exe"},
		strangerPID: {PID: strangerPID, PPID: 4, Name: "owner-app.exe"},
		4:           {PID: 4, PPID: 0, Name: "services.exe"},
	}
	fg := fixtureHwnd

	oldFG, oldPID, oldTitle, oldSnap := focusGetForegroundWindow, focusWindowPID, focusWindowTitle, focusSnapshot
	defer func() {
		focusGetForegroundWindow, focusWindowPID, focusWindowTitle, focusSnapshot = oldFG, oldPID, oldTitle, oldSnap
	}()
	focusGetForegroundWindow = func() uintptr { return fg }
	focusWindowPID = func(hwnd uintptr) uint32 {
		switch hwnd {
		case fixtureHwnd:
			return fixturePID
		case exitedHwnd:
			return exitedPID
		case strangerHwnd:
			return strangerPID
		}
		return 0
	}
	focusWindowTitle = func(hwnd uintptr) string { return fmt.Sprintf("hwnd-%d", hwnd) }
	focusSnapshot = func() (procMap, error) {
		m := procMap{}
		for pid, p := range alive {
			m[pid] = p
		}
		return m, nil
	}

	// Ownership decisions persist once made while the process was alive; the
	// sampler never re-decides a PID from a later, poorer snapshot.
	s := newFocusSampler() // learns the initial links, including both fixtures

	s.sample() // test-owned window holds focus while its process is alive
	delete(alive, fixturePID)
	s.sample() // same window after the process exited: still attributed

	delete(alive, exitedPID) // exits before ever being sampled
	fg = exitedHwnd
	s.sample() // attributed through the link learned while it was alive

	fg = strangerHwnd
	s.sample() // unrelated application: not a theft

	steals := focusStealSamples(s.stopAndSamples())
	got := map[uint32]bool{}
	for _, steal := range steals {
		got[steal.pid] = true
	}
	if !got[fixturePID] || !got[exitedPID] {
		t.Fatalf("theft by exited test processes not detected: steals=%+v", steals)
	}
	if got[strangerPID] {
		t.Fatalf("unrelated process misattributed as a theft: %+v", steals)
	}
	if s.observe(strangerPID, "hwnd-202").owned {
		t.Fatal("final unrelated window decided as owned")
	}
}

func TestShelfResumeIdentityAfterLauncherOptions(t *testing.T) {
	if got := resumeThread("codex.exe --no-daemon --dangerously-bypass-approvals-and-sandbox -m gpt-6.2-astra resume " + shelfFixtureID); got != shelfFixtureID {
		t.Fatalf("missed explicit resume ID: %q", got)
	}
	for _, prefix := range []string{"codex.exe exec ", "codex.exe --model ", "codex.exe -- "} {
		if got := resumeThread(prefix + "resume " + shelfFixtureID); got != "" {
			t.Fatalf("mistook argument for resume subcommand: %q", got)
		}
	}
}

func shelfFixtureMain() bool {
	if os.Getenv("AGENTS_CLI_TEST_SHELF") != "1" {
		return false
	}
	if len(os.Args) > 3 && os.Args[1] == "_attach" && os.Args[2] == "shelf-fixture-window" {
		pid, _ := strconv.ParseUint(os.Args[3], 10, 32)
		if err := attach(uint32(pid)); err != nil {
			os.Exit(2)
		}
		h, _, _ := k32.NewProc("GetConsoleWindow").Call()
		emit(map[string]uintptr{"hwnd": h})
		os.Exit(0)
	}
	if len(os.Args) > 2 && os.Args[1] == "_shelf-wrapper" {
		child := exec.Command(os.Args[2], os.Args[3:]...)
		child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
		_ = child.Run()
		time.Sleep(80 * time.Millisecond)
		os.Exit(0)
	}
	if len(os.Args) > 1 && (os.Args[1] == "_shelf-fixture" || os.Args[1] == "--resume") {
		if os.Args[1] == "--resume" && (len(os.Args) < 3 || os.Args[2] != shelfFixtureID) {
			os.Exit(42)
		}
		if os.Args[1] == "--resume" {
			if os.Getenv("TERM") == "dumb" {
				os.Exit(44)
			}
			// Real TUIs use inherited standard handles, not a reopened CONIN$.
			// A redirected/NUL launch must fail this regression fixture.
			for _, f := range []*os.File{os.Stdin, os.Stdout, os.Stderr} {
				var mode uint32
				if windows.GetConsoleMode(windows.Handle(f.Fd()), &mode) != nil {
					os.Exit(43)
				}
			}
		}
		pid := uint32(os.Getpid())
		started := startTime(pid)
		dir := os.Getenv("CLAUDE_CONFIG_DIR")
		_ = os.MkdirAll(filepath.Join(dir, "sessions"), 0700)
		cwd, _ := os.Getwd()
		b, _ := json.Marshal(map[string]any{"sessionId": shelfFixtureID, "procStart": strconv.FormatInt(started.UnixNano()/100+116444736000000000, 10), "cwd": cwd})
		_ = os.WriteFile(filepath.Join(dir, "sessions", fmt.Sprint(pid)+".json"), b, 0600)
		out, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0)
		if err != nil {
			os.Exit(2)
		}
		k32.NewProc("SetConsoleTitleW").Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("Shelf test fixture"))))
		k32.NewProc("SetConsoleOutputCP").Call(65001)
		if os.Getenv("MASTER_FIXTURE_RECEIPT") != "" {
			_, _ = out.WriteString("Do you want to proceed?\r\n❯ 1. Yes\r\n  2. No\r\nEnter to select\r\n")
		} else if os.Getenv("SHELF_FIXTURE_LAUNCHER_BATCH") == "1" && os.Args[1] == "_shelf-fixture" {
			_, _ = out.WriteString("Claude Code\r\n────────────────────────\r\n❯\u00a0suggested follow-up\r\n────────────────────────\r\n  Opus 5.5 | ctx 68% left (status footer)\r\n  ⏵⏵ bypass permissions on · 2 shells\r\n  ←/→ tabs · esc close\r\n")
			// Leave the caret at the start of the composer suggestion with TUI footer lines below.
			k32.NewProc("SetConsoleCursorPosition").Call(out.Fd(), uintptr((uint32(2)<<16)|2))
		} else {
			_, _ = out.WriteString("Claude Code\r\n────────────────────────\r\n❯ \r\n────────────────────────\r\n? for shortcuts\r\n")
		}
		in, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
		if err != nil {
			os.Exit(2)
		}
		var mode uint32
		_ = windows.GetConsoleMode(windows.Handle(in.Fd()), &mode)
		_ = windows.SetConsoleMode(windows.Handle(in.Fd()), mode|windows.ENABLE_LINE_INPUT|windows.ENABLE_ECHO_INPUT|windows.ENABLE_PROCESSED_INPUT)
		reader := bufio.NewReader(in)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				os.Exit(0)
			}
			if strings.TrimSpace(line) == "/exit" {
				if os.Getenv("SHELF_FIXTURE_IGNORE_EXIT") == "1" {
					continue
				}
				os.Exit(0)
			}
			if path := os.Getenv("MASTER_FIXTURE_RECEIPT"); path != "" {
				_ = os.WriteFile(path, []byte(line), 0600)
				_, _ = out.WriteString("Working (esc to interrupt)\r\n")
			}
		}
	}
	if len(os.Args) > 1 && (os.Args[1] == "_attach" || os.Args[1] == "send" || os.Args[1] == "_shelf-send" || os.Args[1] == "key" || os.Args[1] == "shelf") {
		main()
		os.Exit(0)
	}
	return false
}

func TestShelfNativeSaveCloseResumeRoundTrip(t *testing.T) {
	t.Run("launcher-batch-tui-debris", func(t *testing.T) {
		t.Setenv("SHELF_FIXTURE_LAUNCHER_BATCH", "1")
		testShelfNativeRoundTrip(t, true)
	})
	t.Run("cmd-host-ignores-exit", func(t *testing.T) {
		t.Setenv("SHELF_FIXTURE_IGNORE_EXIT", "1")
		testShelfNativeRoundTrip(t, true)
	})
	for _, host := range []bool{false, true} {
		t.Run(fmt.Sprint("cmd-host-", host), func(t *testing.T) { testShelfNativeRoundTrip(t, host) })
	}
}

func testShelfNativeRoundTrip(t *testing.T, host bool) {
	t.Setenv("TERM", "dumb")
	t.Setenv("AGENTS_CLI_TEST_SHELF", "1")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "claude-profile"))
	t.Setenv("APPDATA", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())
	exe, _ := os.Executable()
	workDir := t.TempDir()
	cmd := exec.Command(exe, "_shelf-fixture")
	if host {
		if os.Getenv("SHELF_FIXTURE_LAUNCHER_BATCH") == "1" {
			bat := filepath.Join(t.TempDir(), "launch-fixture.bat")
			script := fmt.Sprintf("@echo off\r\ncd /d %q\r\n%q _shelf-wrapper %q _shelf-fixture\r\necho.\r\necho [session ended - window kept alive]\r\ncmd /d /k\r\n", workDir, exe, exe)
			if err := os.WriteFile(bat, []byte(script), 0600); err != nil {
				t.Fatal(err)
			}
			cmd = exec.Command("cmd.exe", "/d", "/k", bat)
		} else {
			cmd = exec.Command("cmd.exe", "/d", "/k", exe, "_shelf-fixture")
		}
	}
	cmd.Dir = workDir
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := uint32(cmd.Process.Pid)
	defer func() {
		if m, err := snapshot(); err == nil {
			for _, child := range m.descendants(pid) {
				if h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, child); err == nil {
					_ = windows.TerminateProcess(h, 0)
					windows.CloseHandle(h)
				}
			}
		}
		_ = cmd.Process.Kill()
	}()
	agentPID := pid
	if host {
		until := time.Now().Add(3 * time.Second)
		agentPID = 0
		for time.Now().Before(until) {
			m, _ := snapshot()
			for _, child := range m.descendants(pid) {
				if strings.EqualFold(m[child].Name, filepath.Base(exe)) && !strings.Contains(commandLine(child), "_shelf-wrapper") {
					agentPID = child
					break
				}
			}
			if agentPID != 0 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if agentPID == 0 {
			t.Fatal("fixture agent was not launched by host shell")
		}
		agentHandle, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, agentPID)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(agentHandle)
		defer windows.TerminateProcess(agentHandle, 0)
	}
	var sample watchSample
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		p, err := peek(pid, 0)
		if err == nil && p.Title == "Shelf test fixture" && shelfComposerEmpty("claude", p) {
			started := startTime(pid).Format(time.RFC3339Nano)
			// Read the real console HWND through a detached fixture helper.
			handle := shelfFixtureWindow(pid)
			if handle == 0 {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			if watchWindowTitle(handle) != p.Title {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			wp := watchWindowPID(handle)
			sample = watchSample{Session: Session{PID: pid, AgentPID: agentPID, Tool: "claude", Title: p.Title, Started: startTime(pid).Format(time.RFC3339)}, HWND: handle, RootStarted: started, NamingAgentStarted: startTime(agentPID).Format(time.RFC3339Nano), WindowPID: wp, WindowStarted: startTime(wp).Format(time.RFC3339Nano)}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if sample.PID == 0 {
		p, err := peek(pid, 0)
		t.Fatalf("fixture console did not become ready: %+v %v", p, err)
	}
	if err := writeAdopted(map[string]adopted{fmt.Sprint(pid): {Tool: "claude", Name: "Shelf test fixture", Start: startTime(pid).Format(time.RFC3339)}}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	foreground, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
	focusSamples := startFocusSampler(pid, agentPID)
	defer focusSamples.stopAndSamples()
	sample.Working = !host // Exercise immediate busy shelving as well as graceful idle exit.
	if err := watchShelfAction(dir, "save", "", shelfReviewJSON(sample)); err != nil {
		t.Fatal(err)
	}
	if isAlive(pid) {
		t.Fatal("fixture did not close gracefully")
	}
	entries, err := shelfRead(dir)
	if err != nil || len(entries) != 1 || entries[0].State != "shelved" || entries[0].Conversation != shelfFixtureID {
		t.Fatalf("bad shelf: %+v %v", entries, err)
	}
	if entries[0].Directory != cmd.Dir {
		t.Fatal("working folder was not saved")
	}
	if err = shelfResume(dir, entries[0].ID); err != nil {
		t.Fatal(err)
	}
	entries, _ = shelfRead(dir)
	restored := entries[0]
	focusSamples.addRoot(restored.ResumedPID)
	defer func() {
		if p, err := os.FindProcess(int(restored.ResumedPID)); err == nil {
			p.Kill()
		}
	}()
	if !shelfAlive(restored.ResumedPID, restored.ResumedStart) {
		t.Fatal("resumed fixture is not alive")
	}
	if err = shelfResume(dir, restored.ID); err == nil {
		t.Fatal("repeated Resume created duplicate")
	}
	if err = shelfChange(dir, restored.ID, func(e *shelfEntry) error { e.ResumedPID = 0; e.ResumedStart = ""; e.State = "shelved"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err = shelfResume(dir, restored.ID); err != nil {
		t.Fatal("could not recover spawned process marker:", err)
	}
	recovered, _ := shelfRead(dir)
	if recovered[0].ResumedPID != restored.ResumedPID {
		t.Fatal("missing PID record caused duplicate spawn")
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", fmt.Sprint(restored.ResumedPID)+".json")); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := envVar(restored.ResumedPID, "CLAUDE_CONFIG_DIR"); got != os.Getenv("CLAUDE_CONFIG_DIR") {
		t.Fatal("profile lost")
	}
	if got := shelfWorkingDirectory(restored.ResumedPID); filepath.Clean(got) != filepath.Clean(cmd.Dir) {
		t.Fatalf("restored directory %q", got)
	}
	if len(watchDesktops()) >= 2 {
		b, _ := json.Marshal(restored)
		out, err := runHelperInput(string(b), "shelf-present", fmt.Sprint(restored.ResumedPID))
		if err == nil && len(out) > 0 {
			err = helperErr(out)
		}
		if err != nil {
			t.Fatalf("present resumed fixture: %v output=%q", err, out)
		}
		time.Sleep(100 * time.Millisecond)
	}
	after, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
	checkFocusUnstolen(t, focusSamples, foreground, after)
	t.Log("real hidden console saved current PID/session identity, gracefully exited, resumed same ID/profile/folder, duplicate refused; no owner session touched")
}

func shelfFixtureWindow(pid uint32) uintptr {
	// EnumWindows is read-only and excludes unrelated processes by PID.
	var result uintptr
	callback := syscall.NewCallback(func(h, lp uintptr) uintptr {
		if watchWindowPID(h) == pid {
			result = h
			return 0
		}
		return 1
	})
	watchUser.NewProc("EnumWindows").Call(callback, 0)
	if result != 0 {
		return result
	}
	// Conhost owns the console HWND; the fixture's private PID map is not enough.
	return shelfConsoleHWND(pid)
}

func shelfConsoleHWND(pid uint32) uintptr {
	b, err := runHelper("shelf-fixture-window", fmt.Sprint(pid))
	if err != nil {
		return 0
	}
	var r struct {
		HWND uintptr `json:"hwnd"`
	}
	_ = json.Unmarshal(b, &r)
	return r.HWND
}
