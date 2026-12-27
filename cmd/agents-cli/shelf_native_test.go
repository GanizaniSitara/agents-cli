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

// focusSampler records the PIDs of foreground windows observed while a flow
// runs, so a focus assertion can attribute a change to the test's own
// processes instead of failing on unrelated applications that the owner or
// another session focused mid-flow.
type focusSampler struct {
	stopCh chan struct{}
	once   sync.Once
	mu     sync.Mutex
	pids   []uint32
	titles map[uint32]string
}

func startFocusSampler() *focusSampler {
	s := &focusSampler{stopCh: make(chan struct{}), titles: map[uint32]string{}}
	go func() {
		for {
			select {
			case <-s.stopCh:
				return
			default:
			}
			h, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
			pid := watchWindowPID(h)
			s.mu.Lock()
			s.pids = append(s.pids, pid)
			if _, ok := s.titles[pid]; !ok {
				s.titles[pid] = watchWindowTitle(h)
			}
			s.mu.Unlock()
			time.Sleep(50 * time.Millisecond)
		}
	}()
	return s
}

func (s *focusSampler) stopAndPIDs() ([]uint32, map[uint32]string) {
	s.once.Do(func() { close(s.stopCh) })
	s.mu.Lock()
	defer s.mu.Unlock()
	titles := map[uint32]string{}
	for k, v := range s.titles {
		titles[k] = v
	}
	return append([]uint32(nil), s.pids...), titles
}

// focusOwnedPIDs returns the PIDs the test owns: the test binary, the given
// root processes and their current descendants. Console windows belong to
// conhost children, so the roots alone are not enough.
func focusOwnedPIDs(roots ...uint32) map[uint32]bool {
	list := []uint32{uint32(os.Getpid())}
	for _, r := range roots {
		if r != 0 {
			list = append(list, r)
		}
	}
	owned := map[uint32]bool{}
	for _, r := range list {
		owned[r] = true
	}
	if m, err := snapshot(); err == nil {
		for _, r := range list {
			for _, d := range m.descendants(r) {
				owned[d] = true
			}
		}
	}
	return owned
}

// focusAncestry describes a PID's process chain for failure messages.
func focusAncestry(m procMap, pid uint32) string {
	var parts []string
	for i := 0; i < 8 && pid != 0 && m != nil && m[pid] != nil; i++ {
		parts = append(parts, fmt.Sprintf("%d(%s)", pid, m[pid].Name))
		pid = m[pid].PPID
	}
	return strings.Join(parts, " <- ")
}

// checkFocusUnstolen fails if any foreground window observed during the flow
// (sampled plus the final one) belongs to the test's own processes. Focus
// changes to unrelated applications are logged, not failed: on a shared
// desktop the owner or another session can focus a window mid-flow, which
// endpoint-equality assertions misattribute to the flow under test.
func checkFocusUnstolen(t *testing.T, samples *focusSampler, foreground, after uintptr, roots ...uint32) {
	t.Helper()
	sampled, titles := samples.stopAndPIDs()
	owned := focusOwnedPIDs(roots...)
	m, _ := snapshot()
	var stolen []string
	seen := map[uint32]bool{}
	for _, pid := range append(sampled, watchWindowPID(after)) {
		if owned[pid] && !seen[pid] {
			seen[pid] = true
			name := ""
			if m != nil && m[pid] != nil {
				name = m[pid].Name
			}
			stolen = append(stolen, fmt.Sprintf("pid=%d name=%s title=%q ancestry=%s", pid, name, titles[pid], focusAncestry(m, pid)))
		}
	}
	if len(stolen) != 0 {
		t.Fatalf("flow activated its own window (%s): before hwnd=%v title=%q pid=%d, after hwnd=%v title=%q pid=%d",
			strings.Join(stolen, "; "), foreground, watchWindowTitle(foreground), watchWindowPID(foreground),
			after, watchWindowTitle(after), watchWindowPID(after))
	}
	if after != foreground {
		t.Logf("ambient focus change during flow (before %q pid %d, after %q pid %d); no test-owned window was foreground",
			watchWindowTitle(foreground), watchWindowPID(foreground), watchWindowTitle(after), watchWindowPID(after))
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
	focusSamples := startFocusSampler()
	defer focusSamples.stopAndPIDs()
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
	checkFocusUnstolen(t, focusSamples, foreground, after, pid, agentPID, restored.ResumedPID)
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
