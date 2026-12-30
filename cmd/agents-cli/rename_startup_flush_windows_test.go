package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Synthetic Codex startup and menu fixtures cover a rename attempted before
// the input loop is ready.
var codexMenuScreenLines = []string{
	"  >_ OpenAI Codex (v0.180.0)",
	"     ~",
	"  permissions: YOLO mode",
	"",
	"  Tip: Use /title to choose what appears in your terminal's title.",
	"",
	"",
	"  Select Reasoning Level for GPT-6.3 Astra",
	"",
	"  1. Low (default)    Fast responses with lighter reasoning",
	"› 2. Medium           Balances speed and reasoning depth for everyday tasks",
	"  3. High             Greater reasoning depth for complex problems",
	"  4. Extra high       Extra high reasoning depth for complex problems",
	"  5. Persistent       Keep working on long-running tasks",
	"  6. More reasoning…  Max and Ultra consume usage limits faster",
	"",
	"  enter default · s session · esc back",
}

// First-run startup before the reasoning menu appears: an idle-looking
// composer placeholder is drawn while the input loop is not yet reading keys.
var codexStartupScreenLines = []string{
	"  >_ OpenAI Codex (v0.180.0)",
	"     ~",
	"  permissions: YOLO mode",
	"",
	"  Tip: Use /title to choose what appears in your terminal's title.",
	"",
	"› Ask Codex to do anything",
}

var codexReadyScreenLines = []string{
	"  >_ OpenAI Codex (v0.180.0)",
	"     ~",
	"  permissions: YOLO mode",
	"",
	"› Ask Codex to do anything",
	"",
	"  GPT-6.3 Astra high · ~ · Context 100% left · Sample Name A",
	"  ← for agents · ? for shortcuts",
}

var codexBusyScreenLines = []string{
	"› review the example",
	"• Working on it…",
	"",
	"  GPT-6.3 Astra high · ~ · Context 88% left",
	"  ← for agents · esc to interrupt",
}

func TestCodexStartingScreen(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		want  bool
	}{
		{"reasoning menu", codexMenuScreenLines, true},
		{"first-run startup placeholder", codexStartupScreenLines, true},
		{"ready idle screen", codexReadyScreenLines, false},
		{"busy screen", codexBusyScreenLines, false},
		{"transcript with footer, banner scrolled off", []string{"• some prose", "  GPT-6.3 Astra high · Context 88% left", "  ← for agents · ? for shortcuts"}, false},
		{"empty", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexStartingScreen(tc.lines); got != tc.want {
				t.Fatalf("codexStartingScreen = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCodexMenuScreenRenamePath(t *testing.T) {
	if !codexMenuScreen(codexMenuScreenLines) {
		t.Fatal("reasoning menu not detected as a menu")
	}
	for _, lines := range [][]string{codexStartupScreenLines, codexReadyScreenLines, codexBusyScreenLines} {
		if codexMenuScreen(lines) {
			t.Fatalf("non-menu screen detected as a menu: %q", lines[len(lines)-1])
		}
	}
	if !renameMenu("codex", codexMenuScreenLines) {
		t.Fatal("renameMenu must refuse the reasoning menu")
	}
	if renameMenu("codex", codexReadyScreenLines) {
		t.Fatal("renameMenu refuses a ready screen")
	}
	if renameInputReady("codex", &peekResult{Lines: codexMenuScreenLines, CursorPrefix: "›"}) {
		t.Fatal("rename input must not be ready on a menu screen")
	}
	if !renameInputReady("codex", &peekResult{Lines: codexReadyScreenLines, CursorPrefix: "›"}) {
		t.Fatal("rename input must be ready on an idle ready screen")
	}
	if exactRenameInput("codex", &peekResult{Lines: codexMenuScreenLines, Width: 100}, "/rename Sample Name A", false) {
		t.Fatal("staged input must not verify on a menu screen")
	}
}

func stagedRecords(text string) []inputRecord {
	var recs []inputRecord
	for _, r := range text {
		for _, u := range utf16Units(r) {
			recs = append(recs, keyPair(inputVKPacket, u, 0)...)
		}
	}
	return recs
}

func TestStagedInputPending(t *testing.T) {
	foreign := append(stagedRecords("/rename Sample Name A"), keyPair(0x41, 'A', 0)...)
	for _, tc := range []struct {
		name   string
		staged string
		recs   []inputRecord
		want   bool
	}{
		{"full staging pending", "/rename Sample Name A", stagedRecords("/rename Sample Name A"), true},
		{"TUI consumed a prefix", "/rename Sample Name A", stagedRecords("Name A"), true},
		{"surrogate pair", "😀", stagedRecords("😀"), true},
		{"foreign virtual key pending", "/rename Sample Name A", foreign, false},
		{"different text pending", "/rename Sample Name A", stagedRecords("/rename Sample Name B"), false},
		{"longer than staged", "ab", stagedRecords("abc"), false},
		{"empty buffer", "/rename X", nil, false},
		{"key-ups only", "/rename X", []inputRecord{{EventType: keyEvent, KeyDown: 0, VK: inputVKPacket, Char: 'X'}}, false},
		{"non-key event", "/rename X", []inputRecord{{EventType: 0x0002, VK: inputVKPacket}}, false},
		{"zero char key-down", "/rename X", []inputRecord{{EventType: keyEvent, KeyDown: 1, VK: inputVKPacket, Char: 0}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := stagedInputPending(tc.staged, tc.recs); got != tc.want {
				t.Fatalf("stagedInputPending = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRenameQueuedError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{errors.New(watchRenameBusy), true},
		{errors.New(watchRenameDraft), true},
		{errors.New(watchRenameStarting), true},
		{errors.New(watchRenameTitleSettling), true},
		{errRenameChanged, false},
		{errors.New("something else"), false},
		{nil, false},
	} {
		if got := renameQueuedError(tc.err); got != tc.want {
			t.Fatalf("renameQueuedError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestWatchRenameHarnessStartupGate(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
	}{
		{"first-run startup", codexStartupScreenLines},
		{"reasoning menu", codexMenuScreenLines},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := ""
			read := func() (*peekResult, error) {
				return &peekResult{Lines: tc.lines, Title: "codex", CursorPrefix: "›"}, nil
			}
			send := func(text string) (bool, error) { sent = text; return true, nil }
			_, err := watchRenameHarness("codex", "Sample Name A", func() error { return nil }, read, send, func() error { return nil })
			if err == nil || err.Error() != watchRenameStarting {
				t.Fatalf("error %v, want %q", err, watchRenameStarting)
			}
			if sent != "" {
				t.Fatalf("send called on a starting screen with %q", sent)
			}
		})
	}
	t.Run("ready screen still renames", func(t *testing.T) {
		calls := 0
		read := func() (*peekResult, error) {
			calls++
			title := "old title"
			if calls > 1 {
				title = "Sample Name A"
			}
			return &peekResult{Lines: codexReadyScreenLines, Title: title, CursorPrefix: "›"}, nil
		}
		sent := ""
		send := func(text string) (bool, error) { sent = text; return true, nil }
		got, err := watchRenameHarness("codex", "Sample Name A", func() error { return nil }, read, send, func() error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		if got != "Sample Name A" {
			t.Fatalf("title %q", got)
		}
		if sent != "/rename Sample Name A" {
			t.Fatalf("sent %q", sent)
		}
	})
}

// flushFixtureMain runs in a subprocess so the attach and console input writes
// happen against a disposable hidden conhost, never the test runner's console.
func flushFixtureMain() bool {
	if os.Getenv("AGENTS_CLI_TEST_FLUSH_WORKER") != "1" {
		return false
	}
	pid, err := strconv.ParseUint(os.Args[1], 10, 32)
	if err != nil {
		os.Exit(2)
	}
	staged := os.Args[2]
	foreign := len(os.Args) > 3 && os.Args[3] == "foreign"
	if err := attach(uint32(pid)); err != nil {
		emitError(err)
		os.Exit(1)
	}
	h, err := openConsole("CONIN$")
	if err != nil {
		emitError(err)
		os.Exit(1)
	}
	if err := injectInput(func(recs []inputRecord) error { return writeInput(h, recs) }, time.Sleep, staged, false); err != nil {
		emitError(err)
		os.Exit(1)
	}
	if foreign {
		// A real-keyboard-style event: genuine virtual key, not VK_PACKET.
		if err := writeInput(h, keyPair(0x41, 'A', 0)); err != nil {
			emitError(err)
			os.Exit(1)
		}
	}
	flushed, flushErr := flushStagedInput(h, staged)
	recs, peekErr := pendingInputRecords(h, 512)
	pending := ""
	for _, r := range recs {
		if r.EventType == keyEvent && r.KeyDown != 0 && r.Char != 0 {
			pending += string(rune(r.Char))
		}
	}
	errText := func(e error) string {
		if e == nil {
			return ""
		}
		return e.Error()
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"flushed": flushed, "flushErr": errText(flushErr), "peekErr": errText(peekErr), "pending": pending,
	})
	os.Exit(0)
	return true
}

func TestFlushStagedInputConsole(t *testing.T) {
	startFixture := func(t *testing.T) (uint32, func()) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		fixture := exec.CommandContext(ctx, os.Args[0])
		fixture.Env = append(os.Environ(), "AGENTS_CLI_TEST_NAME_CONSOLE=1")
		fixture.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
		stdout, err := fixture.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdin, err := fixture.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := fixture.Start(); err != nil {
			t.Fatal(err)
		}
		var s watchSample
		if err := json.NewDecoder(stdout).Decode(&s); err != nil {
			stdin.Close()
			cancel()
			_ = fixture.Wait()
			t.Fatal(err)
		}
		return s.PID, func() { stdin.Close(); cancel(); _ = fixture.Wait() }
	}
	runWorker := func(t *testing.T, pid uint32, staged string, foreign bool) map[string]any {
		args := []string{strconv.FormatUint(uint64(pid), 10), staged}
		if foreign {
			args = append(args, "foreign")
		}
		cmd := exec.Command(os.Args[0], args...)
		cmd.Env = append(os.Environ(), "AGENTS_CLI_TEST_FLUSH_WORKER=1")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("worker failed: %v: %s", err, out)
		}
		var res map[string]any
		if err := json.Unmarshal(out, &res); err != nil {
			t.Fatalf("worker output %q: %v", out, err)
		}
		return res
	}
	t.Run("staged keys are discarded", func(t *testing.T) {
		pid, stop := startFixture(t)
		defer stop()
		res := runWorker(t, pid, "/rename Sample Name A", false)
		if res["flushErr"] != "" || res["peekErr"] != "" {
			t.Fatalf("worker errors: %v", res)
		}
		if res["flushed"] == float64(0) {
			t.Fatalf("nothing flushed: %v", res)
		}
		if res["pending"] != "" {
			t.Fatalf("pending after flush: %q", res["pending"])
		}
	})
	t.Run("foreign keys are never discarded", func(t *testing.T) {
		pid, stop := startFixture(t)
		defer stop()
		res := runWorker(t, pid, "/rename Sample Name A", true)
		if res["flushed"] != float64(0) {
			t.Fatalf("flushed input that was not ours: %v", res)
		}
		pending, _ := res["pending"].(string)
		if !strings.Contains(pending, "A") || !strings.Contains(pending, "/rename Sample Name A") {
			t.Fatalf("pending buffer changed unexpectedly: %q", pending)
		}
	})
	t.Run("empty buffer is a no-op", func(t *testing.T) {
		pid, stop := startFixture(t)
		defer stop()
		res := runWorker(t, pid, "", false)
		if res["flushed"] != float64(0) || res["pending"] != "" {
			t.Fatalf("unexpected flush on empty buffer: %v", res)
		}
	})
}
