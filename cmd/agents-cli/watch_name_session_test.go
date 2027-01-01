//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestClaudeLaunchCaption(t *testing.T) {
	for title, want := range map[string]bool{
		`C:\nvm4w\nodejs\claude.exe`:                            true,
		`C:\Windows\system32\cmd.exe - claude --resume example`: true,
		`Command Prompt - "C:\Program Files\Claude\claude.exe"`: true,
		"Release review": false,
		`C:\Windows\system32\cmd.exe - git status`: false,
	} {
		if got := watchClaudeLaunchCaption(title); got != want {
			t.Errorf("%q: got %t, want %t", title, got, want)
		}
	}
}

func TestWatchHarnessRenameConfirmation(t *testing.T) {
	for _, tool := range []string{"agy", "claude", "copilot"} {
		for _, tc := range []struct {
			lines []string
			want  bool
		}{
			{[]string{"> /rename", "  ⎿  Conversation renamed to: Music sheets", ">"}, true},
			{[]string{"❯ /rename Music sheets", "Session renamed to Music sheets", "❯"}, true},
			{[]string{"> /rename Music sheets", "Session renamed to Other name", ">"}, false},
			{[]string{"> /rename Music sheets", ">"}, false},
			{[]string{"> /rename", "Conversation renamed to: Music sheets", "> inspect another topic", "Other reply", ">"}, false},
			{[]string{"Some prose says session renamed to Music sheets", ">"}, false},
		} {
			if got := watchHarnessRenameConfirmed(tool, "Music sheets", tc.lines); got != tc.want {
				t.Fatalf("%s %q => %v", tool, tc.lines, got)
			}
		}
	}
	// Copilot's empty composer shows a placeholder behind the same ❯ marker.
	copilotScreen := []string{"❯ /rename Music sheets", "● Session renamed to: Music sheets", "",
		"────────────", "❯ Type @ to mention files, # for issues/PRs, / for commands, or ? for shortcuts", "────────────", " shift+tab switch mode"}
	if !watchHarnessRenameConfirmed("copilot", "Music sheets", copilotScreen) {
		t.Fatal("Copilot placeholder hid the rename confirmation")
	}
	if watchHarnessRenameConfirmed("copilot", "Music sheets", copilotScreen[2:]) {
		t.Fatal("composer placeholder alone confirmed a rename")
	}
	for _, tc := range []struct {
		line string
		want bool
	}{
		{"GPT-6-Astra · Context 77% left · Music sheets          ⚠ 1 warning", true},
		{"GPT-6-Astra · Context 77% left · Music sheets", true},
		{"GPT-6-Astra · Context 77% left · Music sheets extra", false},
		{"Session renamed to Music sheets", false},
	} {
		if got := watchHarnessRenameConfirmed("codex", "Music sheets", []string{tc.line}); got != tc.want {
			t.Fatalf("%q => %v", tc.line, got)
		}
	}
}

func TestCodexRenameWithShortcutsFooter(t *testing.T) {
	name := "Music · sheets"
	footer := "  GPT-6.2-Astra high · ~ · Context 75% left · " + name
	shortcuts := "  ← for agents · ? for shortcuts          ⚠ 2 warnings · f2 to view"
	if !watchHarnessRenameConfirmed("codex", name, []string{"› Ask Codex to do anything", "", footer, shortcuts}) {
		t.Fatal("missed the live thread name above the shortcuts")
	}
	for _, lines := range [][]string{
		{footer, "› Ask Codex to do anything", shortcuts},
		{footer + " extra", shortcuts},
		{"user prose · Context 75% left · " + name, shortcuts},
	} {
		if watchHarnessRenameConfirmed("codex", name, lines) {
			t.Fatalf("accepted %q", lines)
		}
	}
}

func TestCodexRenameStatusReadback(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	panel := []string{"/status", "", "  >_ OpenAI Codex (v0.170.0)", "  Session: " + id, "› Ask Codex to do anything"}
	history, got := watchCodexStatus(panel)
	if history == "" || got != id {
		t.Fatalf("status identity %q %q", history, got)
	}
	if h, _ := watchCodexStatus(append(panel, "shortcuts")); h != history {
		t.Fatal("footer repaint counted as a fresh /status")
	}
	if h, got := watchCodexStatus(append(append([]string{}, panel...), panel...)); h == history || got != id {
		t.Fatal("missed a fresh /status")
	}
	dir := t.TempDir()
	data := `{"id":"` + id + `","thread_name":"Old"}
{"id":"other","thread_name":"Other"}
{"id":"` + id + `","thread_name":"Music · sheets"}`
	if err := os.WriteFile(filepath.Join(dir, "session_index.jsonl"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if !watchCodexSavedName(dir, id, "Music · sheets") || watchCodexSavedName(dir, id, "Old") || watchCodexSavedName(dir, id, "Other") {
		t.Fatal("must read the latest full name of this exact thread")
	}
	if !watchRenameTitleExpected("codex", "Old", "Music...", "Music · sheets") || watchRenameTitleExpected("codex", "Old", "Another...", "Music · sheets") {
		t.Fatal("unexpected treatment of abbreviated Codex titles")
	}
}

func TestWatchHarnessRenameSingleSendAndGuards(t *testing.T) {
	idle := []string{"────────", ">", "────────", "? for shortcuts"}
	for _, mode := range []string{"success", "uncertain", "confirmed-after-uncertain", "timeout", "replaced", "busy", "draft", "independent-title"} {
		t.Run(mode, func(t *testing.T) {
			reads, sends, validations := 0, 0, 0
			validate := func() error {
				validations++
				if mode == "replaced" && validations > 2 {
					return errors.New("replaced")
				}
				return nil
			}
			read := func() (*peekResult, error) {
				reads++
				if reads == 1 {
					lines := idle
					if mode == "busy" {
						lines = []string{"esc to cancel"}
					}
					if mode == "draft" {
						lines = []string{"────────", "> user draft", "────────", "? for shortcuts"}
					}
					return &peekResult{Title: "Old title", Lines: lines}, nil
				}
				title := "Music sheets"
				if mode == "uncertain" {
					return &peekResult{Title: "Old title", Lines: idle}, nil
				}
				if mode == "independent-title" {
					title = "Other owner's title"
				}
				return &peekResult{Title: title, Lines: []string{"> /rename", "  ⎿  Conversation renamed to: Music sheets", ">"}}, nil
			}
			send := func(text string) (bool, error) {
				sends++
				if text != "/rename Music sheets" {
					t.Fatalf("sent %q", text)
				}
				return mode != "uncertain" && mode != "confirmed-after-uncertain", nil
			}
			pause := func() error {
				if mode == "timeout" || (mode == "uncertain" && reads > 1) {
					return errors.New("deadline")
				}
				return nil
			}
			title, err := watchRenameHarness("agy", "Music sheets", validate, read, send, pause)
			if mode == "success" || mode == "confirmed-after-uncertain" {
				if err != nil || title != "Music sheets" {
					t.Fatalf("%q %v", title, err)
				}
			} else if err == nil || title != "" {
				t.Fatalf("unsafe confirmation: %q %v", title, err)
			}
			wantSends := 1
			if mode == "busy" || mode == "draft" {
				wantSends = 0
				want := map[string]string{"busy": watchRenameBusy, "draft": watchRenameDraft}[mode]
				if err.Error() != want {
					t.Fatalf("%s should queue, got %v", mode, err)
				}
			}
			if sends != wantSends {
				t.Fatalf("%d sends want %d", sends, wantSends)
			}
		})
	}
}

func TestWatchHarnessRenameTitleConfirmsOnTimeout(t *testing.T) {
	idle := []string{"────────", ">", "────────", "? for shortcuts"}
	for _, after := range []string{"Music sheets", "Something else"} {
		reads, pauses := 0, 0
		read := func() (*peekResult, error) {
			reads++
			if reads == 1 {
				return &peekResult{Title: "Old title", Lines: idle}, nil
			}
			return &peekResult{Title: after, Lines: []string{"> /rename Music sheets", ">"}}, nil
		}
		pause := func() error {
			pauses++
			if pauses > 3 {
				return errors.New("deadline")
			}
			return nil
		}
		title, err := watchRenameHarness("copilot", "Music sheets", func() error { return nil }, read,
			func(string) (bool, error) { return true, nil }, pause)
		if after == "Music sheets" && (err != nil || title != "Music sheets") {
			t.Fatalf("retitled window not accepted: %q %v", title, err)
		}
		if after != "Music sheets" && err == nil {
			t.Fatalf("unrelated title accepted: %q", title)
		}
	}
}

func TestAgyRenameDecoratedTitle(t *testing.T) {
	review := watchNameReview{Sample: watchSample{Session: Session{Tool: "agy", Title: "Old"}}}
	if !review.acceptsRenameTitle("Antigravity CLI · Old") || review.acceptsRenameTitle("Antigravity CLI · Other") {
		t.Fatal("review must match the original session title")
	}
	idle := []string{"────────", ">", "────────", "? for shortcuts"}
	frame := &peekResult{Title: "Old", Lines: idle}
	title, err := watchRenameHarness("agy", "New", func() error { return nil },
		func() (*peekResult, error) { copied := *frame; return &copied, nil },
		func(string) (bool, error) { frame.Title = "Antigravity CLI · New"; return true, nil },
		func() error {
			if frame.Title == "Old" {
				return errors.New("command was not sent")
			}
			return nil
		})
	if err != nil || title != frame.Title {
		t.Fatalf("native title confirmation: %q %v", title, err)
	}
}

func TestWatchHarnessRenameCapability(t *testing.T) {
	for _, tool := range []string{"agy", "claude", "copilot", "codex", "opencode", "qwen"} {
		if !watchHarnessRenameSupported(tool) {
			t.Fatal(tool)
		}
	}
	if !watchHarnessRenameSupported("vibe") || !watchHarnessRenameConfirmed("vibe", "Probe", []string{`✓ Session renamed to "Probe".`}) {
		t.Fatal("Vibe native rename confirmation missing")
	}
	for _, tool := range []string{"gemini", "other", ""} {
		if watchHarnessRenameSupported(tool) {
			t.Fatal("unverified harness", tool)
		}
	}
	if !watchRenameComposerEmpty("codex", []string{"› Ask Codex to do anything", "GPT-6 · Context 50% left"}) {
		t.Fatal("Codex placeholder not idle")
	}
	if watchRenameComposerEmpty("codex", []string{"› my unfinished draft", "GPT-6 · Context 50% left"}) {
		t.Fatal("Codex draft overwritten")
	}
	if watchRenameComposerEmpty("codex", []string{"›", "  unfinished second line", "GPT-6 · Context 50% left"}) {
		t.Fatal("multiline Codex draft overwritten")
	}
}

func TestClaudeRenameConfirmationCurrentOutputAndBorder(t *testing.T) {
	// Live Claude Code output places a non-breaking space (\u00a0) after ⎿
	// and displays the active session name inside the top composer border.
	nbspTranscript := []string{
		"> /rename INBOX",
		"  ⎿ \u00a0Session renamed to: INBOX",
		"",
		"──────────────────────────",
		">\u00a0",
		"──────────────────────────",
	}
	if !watchHarnessRenameConfirmed("claude", "INBOX", nbspTranscript) {
		t.Fatal("non-breaking space after ⎿ prevented Claude rename confirmation")
	}

	alreadyNamed := []string{
		"❯ /rename INBOX",
		"  ⎿ \u00a0Session is named: INBOX",
		"──────────────────────────",
		"❯\u00a0",
		"──────────────────────────",
	}
	if !watchHarnessRenameConfirmed("claude", "INBOX", alreadyNamed) {
		t.Fatal("Session is named wording was not confirmed")
	}

	borderOnly := []string{
		"Some earlier output that scrolled past /rename",
		"──────────────────────────────────────────────── INBOX ─",
		">\u00a0Try \"refactor <filepath>\"",
		"────────────────────────────────────────────────────────",
		"  auto mode on",
	}
	if !watchHarnessRenameConfirmed("claude", "INBOX", borderOnly) {
		t.Fatal("bordered composer session name did not confirm Claude rename")
	}
	if watchHarnessRenameConfirmed("claude", "OTHER", borderOnly) {
		t.Fatal("wrong name confirmed from Claude composer border")
	}
	emptyBorder := []string{
		"────────────────────────────────────────────────────────",
		">\u00a0",
		"────────────────────────────────────────────────────────",
	}
	if watchHarnessRenameConfirmed("claude", "INBOX", emptyBorder) {
		t.Fatal("unnamed composer border falsely confirmed Claude rename")
	}
	if watchHarnessRenameConfirmed("claude", "INBOX", []string{"> /rename INBOX", "  ⎿ \u00a0Another live session goes by \"INBOX\", so this session is now \"INBOX 2\".", "──── INBOX 2 ─", ">\u00a0", "────────"}) {
		t.Fatal("deduplicated fallback name must not confirm requested name")
	}
	// A pre-existing border must not confirm while /rename is still sitting unsubmitted in the composer.
	unsubmitted := []string{
		"──────────────────────────────────────────────── INBOX ─",
		">\u00a0/rename INBOX",
		"────────────────────────────────────────────────────────",
	}
	if watchHarnessRenameConfirmed("claude", "INBOX", unsubmitted) {
		t.Fatal("unsubmitted composer draft falsely confirmed from pre-existing border")
	}
	// Long names in an 80-column console may leave fewer than 3 leading dashes.
	longName := "Investigate long session name that nearly fills the eighty column border"
	longBorder := []string{
		"─ " + longName + " ─",
		">\u00a0",
		"────────────────────────────────────────────────────────────────────────",
	}
	if !watchHarnessRenameConfirmed("claude", longName, longBorder) {
		t.Fatal("narrow border dashes prevented Claude rename confirmation")
	}

	// Claude may prefix its own window title with a status glyph after rename.
	if !watchRenameTitleExpected("claude", "cmd.exe - claude", "✳ INBOX", "INBOX") {
		t.Fatal("Claude status-prefixed title was rejected as independent title change")
	}
	if watchRenameTitleExpected("claude", "cmd.exe - claude", "✳ OTHER", "INBOX") {
		t.Fatal("unrelated Claude title was accepted")
	}
	if !watchRenameTitleMatches("claude", "✳ INBOX", "cmd.exe - claude", "INBOX") {
		t.Fatal("Claude status-prefixed console title failed watchDoRename title guard")
	}
	if watchRenameTitleMatches("claude", "✳ OTHER", "cmd.exe - claude", "INBOX") {
		t.Fatal("unrelated Claude title passed watchDoRename title guard")
	}

	// Saved names must persist for panel labels and Terminal tab matching even
	// after the console title drifts or Claude adds a status glyph prefix.
	saved := map[string]watchNameRecord{
		watchNameKey(watchSample{Session: Session{PID: 1, AgentPID: 2}, RootStarted: "r", NamingAgentStarted: "a"}): {Name: "INBOX"},
	}
	claudeLaunch := watchSample{
		Session:            Session{PID: 1, AgentPID: 2, Tool: "claude", Name: "OLD-SLUG", Title: "✳ INBOX"},
		RootStarted:        "r",
		NamingAgentStarted: "a",
	}
	watchApplyNameRecord(&claudeLaunch, saved, true)
	if claudeLaunch.Name != "INBOX" {
		t.Fatalf("Claude status-prefixed title did not apply saved panel name: got %q", claudeLaunch.Name)
	}
	codexDrifted := watchSample{
		Session:            Session{PID: 1, AgentPID: 2, Tool: "codex", Title: "Find and reorder items"},
		RootStarted:        "r",
		NamingAgentStarted: "a",
	}
	watchApplyNameRecord(&codexDrifted, saved, true)
	if codexDrifted.Name != "INBOX" {
		t.Fatalf("drifted Codex title dropped saved name: got %q", codexDrifted.Name)
	}

	// End-to-end watchRenameHarness with bordered composer confirmation returns
	// the live console title so watchRenameWindow can still apply the window title.
	reads := 0
	title, err := watchRenameHarness(
		"claude",
		"INBOX",
		func() error { return nil },
		func() (*peekResult, error) {
			reads++
			if reads == 1 {
				return &peekResult{Title: "cmd.exe - claude", Lines: emptyBorder}, nil
			}
			return &peekResult{Title: "cmd.exe - claude", Lines: borderOnly}, nil
		},
		func(cmd string) (bool, error) {
			if cmd != "/rename INBOX" {
				t.Fatalf("unexpected rename command %q", cmd)
			}
			return true, nil
		},
		func() error { return nil },
	)
	if err != nil || title != "cmd.exe - claude" {
		t.Fatalf("bordered Claude rename failed: title=%q err=%v", title, err)
	}
}
