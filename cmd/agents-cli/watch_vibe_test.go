//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVibeLiveDraftWait(t *testing.T) {
	lines := []string{"Task complete.", "──────────────── accept edits · auto-approve ─", "> yes", "", "", "────────────────────────────", "~ Mistral Large 4[high] · 97.5k/202k tokens (48%)"}
	if got := guessState("vibe", lines); got != "prompt" {
		t.Fatalf("live draft wait missed: %s", got)
	}
	lines[2] = ">"
	if got := guessState("vibe", lines); got != "idle" {
		t.Fatalf("empty composer: %s", got)
	}
	lines = append([]string{"⠙ Initializing…"}, lines...)
	if got := guessState("vibe", lines); got != "busy" {
		t.Fatalf("initializing: %s", got)
	}
}

// Captured live 2026-12-20 (PID 245028) while the ask_user_question widget
// was on screen: agents-cli reported "busy" because the braille spinner
// glyphs in the "User input required…" status line hit the shared spinner
// heuristic. The widget means the turn is parked on the owner.
func TestVibeQuestionWidgetWait(t *testing.T) {
	lines := []string{
		"⏵ Called 1 tool, thought",
		"",
		"  Capture running. Now triggering the question widget in this window:",
		"",
		"□ Asking While this question widget is on screen, agents-cli is probably showing this session as RUNNING/working instead of",
		"         yellow/waiting. Where did you originally notice the misdiagnosis?",
		"",
		"⠈⠉ User input required… (1m12s Esc/Ctrl+C to interrupt)",
		"┌───────────────────────────────────────────────────────────────────────────────┐",
		"│ While this question widget is on screen, agents-cli is probably showing this │",
		"│ yellow/waiting. Where did you originally notice the misdiagnosis?             │",
		"│                                                                               │",
		"│   1. This window - The window you're typing in now                            │",
		"│   2. Another Vibe window - A different Vibe console window                    │",
		"│   3. Multiple windows - Several windows showed it                             │",
		"│   4. Type your answer...                                                      │",
		"│                                                                               │",
		"│─↑↓/jk navigate  Enter select  Esc cancel──────────────────────────────────────│",
		"└:                                           usage ▌ 8% · ctx ██┘",
	}
	if got := guessState("vibe", lines); got != "prompt" {
		t.Fatalf("question widget wait misread: %s", got)
	}
	// The status line alone (box scrolled off) still means waiting.
	if got := guessState("vibe", lines[6:8]); got != "prompt" {
		t.Fatalf("status-line-only wait misread: %s", got)
	}
	// A plain generating spinner must stay busy.
	busy := []string{"⏵ Ran 2 commands, thought", "", " ⢲ Generating… (33s Esc/Ctrl+C to interrupt)", ">"}
	if got := guessState("vibe", busy); got != "busy" {
		t.Fatalf("generating spinner regressed: %s", got)
	}
}

func TestVibeGeneratingWithTodoOverModeRule(t *testing.T) {
	lines := []string{
		" ⢲1Generating… (5m59s Esc/Ctrl+C to interrupt)",
		"▶─1/7 ·─Read data ─────────── Model · auto approve ─",
		">                         Model",
		"",
		"──     ─       ──────────────────────",
		"~                          usage 71%",
	}
	if got := guessState("vibe", lines); got != "busy" {
		t.Fatalf("generating with a todo overlay: %s", got)
	}
	// The completed checklist survives into the next turn.
	lines[1] = "☑─7/7 ·─All todos complete ─────────── Model · auto approve ─"
	if got := guessState("vibe", lines); got != "busy" {
		t.Fatalf("generating after checklist completion: %s", got)
	}
	lines[0] = "User input required…"
	if got := guessState("vibe", lines); got != "prompt" {
		t.Fatalf("waiting for an answer: %s", got)
	}
}

// Captured live 2026-12-20 (PID 797656): actively generating, but the mode
// rule's spaced "auto approve" matched promptRe's Approve alternative (the
// earlier fix only excluded hyphenated "auto-approve") and the screen
// classified as "prompt" because the composer frame was not cleanly readable.
func TestVibeGeneratingAutoApproveRule(t *testing.T) {
	lines := []string{
		"⏵ Thought",
		"",
		"  Wire the new filters into the existing daily job. Let me find",
		"  that job setup.",
		"",
		"■ Called 1 tool, ran 1 command",
		"",
		" ⢲ Generating… (33s Esc/Ctrl+C to interrupt)",
		"─────────────────────────────────────────────────────── Mistral 5 Flash (Preview)[high] · auto approve ─",
		">",
		"",
		" ─                                                      ───────────────────────────────────────────────",
		"─:                                                   usage ▌      8% · ctx ▊      48.7k/400─",
		"                                                                   usage ▌      8% · ctx █      67",
	}
	if got := guessState("vibe", lines); got != "busy" {
		t.Fatalf("generating screen with auto-approve mode rule misread: %s", got)
	}
}

// Captured live 2026-12-28: after a question is answered, Vibe can leave the
// widget's key hint under the restored composer. The turn was running, but
// the leftover hint reported it as waiting for over four hours.
func TestVibeStaleQuestionHint(t *testing.T) {
	const hint = "  ←→ questions  ↑↓/jk navigate  Enter select  Esc cancel"
	const rule = "───────────────────────────────────────── Mistral 5 Flash (Preview)[max] · auto approve ─"
	debris := []string{
		" ─                                                      ────────────────────────────────",
		"─:\\work                                              usage █▎     20% · ctx ██▊    184k/400─",
		"                                                          ▍      2          █▍   229",
	}
	clean := []string{"────────────────────────────────────────────────────────", "~     usage █▎     20% · ctx ██▊    184k/400k"}
	screen := func(status, input string, footer []string) []string {
		return append([]string{"■ Ran 1 command, thinking", "", status, rule, input, hint}, footer...)
	}
	for name, footer := range map[string][]string{"debris": debris, "clean": clean, "hint last": nil} {
		for _, status := range []string{"⠋  Running command… (6m26s Esc/Ctrl+C to interrupt)", "⠘⠉ Generating… (6m34s Esc/Ctrl+C to interrupt)"} {
			lines := screen(status, ">", footer)
			if got := guessState("vibe", lines); got != "busy" {
				t.Errorf("%s: running turn with stale hint -> %s", name, got)
			}
			if c, ok := screenComposer("vibe", lines); ok && c.draft != "" {
				t.Errorf("%s: stale hint read as a draft: %q", name, c.draft)
			}
			if lines[5] != hint {
				t.Fatalf("%s: input lines were modified", name)
			}
		}
		if got := guessState("vibe", screen("Task complete.", ">", footer)); got != "idle" {
			t.Errorf("%s: finished turn with stale hint -> %s", name, got)
		}
	}
	// Transcript wording must not outrank the live status row.
	chatty := append([]string{"  Yes, that worked. Allow a minute for it to finish."}, screen("⠋  Running command… (9s Esc/Ctrl+C to interrupt)", ">", debris)...)
	if got := guessState("vibe", chatty); got != "busy" {
		t.Errorf("running turn with approval words in transcript -> %s", got)
	}
	// A typed draft must still be protected.
	if c, ok := screenComposer("vibe", screen("Task complete.", "> keep this", clean)); !ok || c.draft != "keep this" {
		t.Errorf("draft beside stale hint: %q %v", c.draft, ok)
	}
	// A real question replaces the composer, even if an old rule is still visible.
	open := []string{rule, "⠈⠉ Working… (1m12s Esc/Ctrl+C to interrupt)", "│ Which one?", "│   1. First", hint}
	if got := guessState("vibe", open); got != "prompt" {
		t.Errorf("open question -> %s", got)
	}
}

// Captured live 2026-12-28: partial redraws break the composer's bottom border.
func TestVibeBrokenComposerBorder(t *testing.T) {
	const rule = "───────────────────────────────────────── Mistral 5 Flash (Preview)[max] · auto approve ─"
	const stale = " ─A prior answer is still painted here.        ─        ─"
	for _, tc := range []struct{ input, continuation, want string }{
		{">", "", ""},
		{"> first", "  second", "first\nsecond"},
		{">", "  ─actual draft        ─", "─actual draft        ─"},
	} {
		c, ok := screenComposer("vibe", []string{rule, tc.input, tc.continuation, stale, "", "────────"})
		if !ok || c.draft != tc.want {
			t.Errorf("overpainted border: got %q, want %q", c.draft, tc.want)
		}
	}
	const broken = "──    ─    ─  ─     ─    ─  ─         ──── ──────────────────────"
	footer := []string{"", broken, " › Main conversation", "~          usage █▎     19% · ctx ████▉         0"}
	draft := append([]string{"□ Read 1 file, thought", "", rule, "> start the machines as well"}, footer...)
	if got := guessState("vibe", draft); got != "prompt" {
		t.Errorf("unsent draft with broken border -> %s", got)
	}
	if c, ok := screenComposer("vibe", draft); !ok || c.draft != "start the machines as well" {
		t.Errorf("draft with broken border: %q %v", c.draft, ok)
	}
	// Queued messages above the rule are already sent, not a draft.
	queued := append([]string{"────────────────────────", "> first queued message", "> second queued message", "",
		"⣠  Generating… (9m53s Esc to interrupt · Enter to steer)", rule, ">"}, footer...)
	if c, ok := screenComposer("vibe", queued); !ok || c.draft != "" {
		t.Errorf("queued messages read as a draft: %q %v", c.draft, ok)
	}
	if got := guessState("vibe", queued); got != "busy" {
		t.Errorf("running turn with queued messages -> %s", got)
	}
}

// Captured live 2026-12-28: "smart approve" was not a known mode and the clock
// glyph is not a spinner, so a turn waiting on its own background task read idle.
func TestVibeEveryModeRule(t *testing.T) {
	for _, mode := range []string{"ask", "accept edits", "smart approve", "smart-approve", "auto approve", "my reviewer"} {
		foot := []string{"▶ 2/4 · Run focused tests                Cmd/Alt+\\ plan",
			"──────────────────────── Mistral 5 Flash (Preview)[max] · " + mode + " ─", ">", "", "",
			"────────────────────────────────────────────────", "~       usage █▎     20% · ctx ███▎   220k/400k"}
		busy := append([]string{"◷ Waiting for 1 background task… (37m12s Esc/Ctrl+C to interrupt) · send a message to steer"}, foot...)
		if got := guessState("vibe", busy); got != "busy" {
			t.Errorf("%s: waiting on a background task -> %s", mode, got)
		}
		if got := guessState("vibe", append([]string{"Task complete."}, foot...)); got != "idle" {
			t.Errorf("%s: finished turn -> %s", mode, got)
		}
	}
}

// Captured live 2026-12-28: a finished turn with a half-erased hint read as a draft.
func TestVibeErasedQuestionHint(t *testing.T) {
	screen := func(input, below string) []string {
		return []string{"  All done.", "", "", "──────────────── Mistral 5 Flash (Preview)[max] · auto approve ─", input, below,
			" ─                                          ────────────────", "─:\\work            usage █▎     20% · ctx ██▊    184k/400─"}
	}
	for _, below := range []string{"                         i  t   E       l         c", "  ↑↓/jk navigate  Enter select  Esc cancel"} {
		if got := guessState("vibe", screen(">", below)); got != "idle" {
			t.Errorf("remnant %q -> %s", below, got)
		}
	}
	for _, typed := range []string{"  second line", "  c", "  Enter the city"} {
		if c, ok := screenComposer("vibe", screen(">", typed)); !ok || c.draft == "" {
			t.Errorf("typed text %q was discarded", typed)
		}
	}
}

// Synthetic regression fixture: a completed todo overpainted the
// left half of the mode rule while a plan/references row sat between the
// spinner and the rule. That screen previously fell through to promptRe and
// matched "approve" in "auto approve", reporting "prompt" while generating —
// and after the turn finished, Vibe left the frozen "Generating…" text beside
// its session survey until runtime reconciliation checked caption/journal state.
func TestVibeExampleOverpaintedRulePlanRowAndFrozenSpinner(t *testing.T) {
	exampleScreen := []string{
		"  Should the example keep its current layout or use a simpler one?",
		"⠈⠙ Generating… (1m15s Esc/Ctrl+C to interrupt)                   How's your session with Vibe?  1: good  2: fine  3: bad  0: snooze",
		"  1                                                             d references                                         Cmd/Alt+\\ plan",
		"☑─4─────All todos complete                                                  ─────── Mistral 5 Flash (Preview)[max] · auto approve ─",
		">",
		"",
		"",
		"───────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────",
		"~                                                                                           usage ████▍  73% · ctx ██▉    190k/400k",
	}
	if got := guessState("vibe", exampleScreen); got != "busy" {
		t.Fatalf("overpainted mode rule with intermediate plan row -> %s, want busy", got)
	}
	// While actively running (caption ">> Example", journal "running"), stays busy.
	if st, draft := vibeReconcileState("busy", false, ">> Example", exampleScreen, "running"); st != "busy" || draft {
		t.Fatalf("running Example reconcile -> %s draft=%v", st, draft)
	}
	// After turn completion (caption "Example", journal "idle"), the frozen spinner
	// row is cleared to idle rather than lingering as busy or false prompt.
	if st, draft := vibeReconcileState("busy", false, "Example", exampleScreen, "idle"); st != "idle" || draft {
		t.Fatalf("finished Example with frozen spinner -> %s draft=%v, want idle", st, draft)
	}
	// Queued-message generation uses "Esc to interrupt · Enter to steer" and
	// can suffer missing letters in the model name on partial redraws.
	queuedGenerating := []string{
		"» Queued",
		"──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────",
		"> Keep the example title and style.",
		"⠦  Generating… (31s Esc to interrupt · Enter to steer · Ctrl+C tdHow'sryourssession with Vibe?  1: good  2: fine  3: bad  0: snooze",
		"☑ 4/4 · All todos complete                                                                                           Cmd/Alt+\\ plan",
		"─────────────────────────────────────────────────────────────────────────────────── Mis ral 5 Flash (Pr view)[max] · auto approve ─",
		">",
		"",
		"──        ─         ─      ─  ─  ─         ─          ─    ─  ─   ─    ─    ─    ─ ─    ─ ─    ─       ────────────────────────────",
		"~                                                                                           usage ████▍  73% · ctx ██▉    190k/400k",
	}
	if got := guessState("vibe", queuedGenerating); got != "busy" {
		t.Fatalf("queued generating screen -> %s, want busy", got)
	}
}

// Synthetic regression fixtures for restored-composer and border debris:
// framed question/permission footers left below a restored composer, col-0
// overpainted borders, missing bottom borders above "N subagents waiting", and
// right-aligned model fragments left on the ">" prompt row.
func TestVibeFramedDialogDebrisAndDamagedBorders(t *testing.T) {
	const rule = "─────────────────────────────────────────────────────────────────────────────────── Mistral 5 Flash (Preview)[max] · auto approve ─"
	framedFooters := [][]string{
		{
			"│─↑↓/jk navigate  Enter select  Esc cancel              ───────────────────────────────────────────────────────────────────────────│",
			"└                                                                                           usage ████▎  71% · ctx ████   270k/400┘",
			"~                                                                                           usage ████▍  72% · ctx ████▏  275k/400k",
		},
		{
			"│ ↑↓/jk navigate  Enter select  Esc reject                                                                                        │",
			"└─────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────┘",
			"~                                                                                           usage ████▍  73% · ctx ██     133k/400k",
		},
		{
			"─Example task is noted and the owner has been notified. The original example and the untouched snapshot remain unchanged.        ─        ─",
			"6 subagents waiting",
			"~                                                                                          usage ████▎  71% · ctx ▋      40.5k/400k",
		},
		{
			"─› Main conversation─        ──────────────────────────────────────────────────────────────────────────────────────────────────────",
			"1 subagent waiting",
			"~                                                                                           usage ███▍   56% · ctx ██▏    140k/400k",
		},
		{
			"2 subagents waiting",
			"~                                                                 usage ▏      0% · ctx ███▊   247k/400k",
		},
	}
	for idx, footer := range framedFooters {
		busy := append([]string{"⠋  Generating… (42s Esc/Ctrl+C to interrupt)", rule, ">"}, footer...)
		if got := guessState("vibe", busy); got != "busy" {
			t.Fatalf("case %d generating -> %s, want busy", idx, got)
		}
		idle := append([]string{"  Done.", rule, ">"}, footer...)
		if got := guessState("vibe", idle); got != "idle" {
			t.Fatalf("case %d finished -> %s, want idle", idx, got)
		}
		if c, ok := screenComposer("vibe", idle); !ok || c.draft != "" {
			t.Fatalf("case %d composer draft=%q ok=%v, want empty", idx, c.draft, ok)
		}
	}

	// Stale right-aligned model tag left on the ">" row after a scroll.
	staleModelPrompt := []string{
		"  Done.",
		rule,
		">                                                                                  Mistral 5 Flash (Preview)[max]",
		"───────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────",
		"~                                                                                           usage ███▏   51% · ctx ██▉    189k/400k",
	}
	if got := guessState("vibe", staleModelPrompt); got != "idle" {
		t.Fatalf("stale right-aligned model tag on prompt row -> %s, want idle", got)
	}
	// A synthetic draft mentioning the model right after "> " is still kept.
	realDraft := append([]string(nil), staleModelPrompt...)
	realDraft[2] = "> Mistral 5 Flash (Preview)[max]"
	if got := guessState("vibe", realDraft); got != "prompt" {
		t.Fatalf("real draft mentioning model -> %s, want prompt", got)
	}
}

func TestVibeUnifiedSessionStatusAndCaptionReconcile(t *testing.T) {
	profile := t.TempDir()
	id := "00000000-0000-0000-0000-000000000001"
	udir := filepath.Join(profile, "logs", "session", "unified", id)
	genDir := filepath.Join(udir, "generations", "0000000000000001")
	journalDir := filepath.Join(udir, "journal")
	for _, d := range []string{genDir, journalDir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(udir, "CURRENT"), []byte(`{"generation":"0000000000000001","snapshot_sequence":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(genDir, "projection-state.json"), []byte(`{"snapshot":{"session":{"status":{"type":"idle"}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	// Empty rotated journal falls back to compacted generation snapshot ("idle").
	jpath := filepath.Join(journalDir, "0000000000000002.jsonl")
	if err := os.WriteFile(jpath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got := vibeUnifiedSessionStatus(profile, id); got != "idle" {
		t.Fatalf("compacted snapshot status = %q, want idle", got)
	}
	// Oversized (>300KB) journal record ending in set_envelope ("running") must
	// still parse cleanly from the bounded tail read.
	huge := strings.Repeat("x", 300*1024)
	record := `{"payload":{"delta":[{"op":"replace_entry","entry":{"outputText":"` + huge + `"}},{"op":"set_envelope","state":{"session":{"status":{"activeTurnId":"turn-1","type":"running"}}}}]},"sequence":2,"type":"projection_delta"}` + "\n"
	if err := os.WriteFile(jpath, []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	if got := vibeUnifiedSessionStatus(profile, id); got != "running" {
		t.Fatalf("oversized journal tail status = %q, want running", got)
	}

	// Running caption ">> ..." overrides any corrupted idle/prompt screen read.
	s := Session{Tool: "vibe", Title: ">> Example"}
	s.classifyScreen([]string{"corrupted frame", "> partial"})
	if s.State != "busy" || s.DraftPresent {
		t.Fatalf("running caption classifyScreen -> state=%s draft=%v", s.State, s.DraftPresent)
	}
	// Blocked caption "? ..." marks prompt immediately.
	s.Title = "? Example"
	s.classifyScreen([]string{"⠋ Running command… (4s Esc/Ctrl+C to interrupt)"})
	if s.State != "prompt" {
		t.Fatalf("blocked caption classifyScreen -> state=%s, want prompt", s.State)
	}
	// Running journal keeps non-dialog screens busy, but yields to a real
	// open permission box when the caption lacks a prefix.
	if st, _ := vibeReconcileState("idle", false, "Custom Title", []string{"corrupted redraw", ">"}, "running"); st != "busy" {
		t.Fatalf("running journal on non-dialog screen -> %s, want busy", st)
	}
	approval := []string{
		" ⣠ Running command… (1s Esc/Ctrl+C to interrupt)",
		"│ Permission for the file_system.bash tool (mkdir *) │",
		"│ › 1. Allow once                                    │",
		"│ ↑↓/jk navigate  Enter select  Esc reject           │",
	}
	if st, _ := vibeReconcileState("prompt", false, "Custom Title", approval, "running"); st != "prompt" {
		t.Fatalf("running journal must preserve live approval dialog -> %s", st)
	}
}

func TestVibeTaskCompleteSuffixPreservesRenamedLabel(t *testing.T) {
	names := map[string]watchNameRecord{
		"1042/root/1043/agent": {Name: "Example"},
	}
	for _, title := range []string{"Example", ">> Example", "? Example", "Example - Task Complete", "? Example - Action Required", "Example - Task failed"} {
		s := watchSample{
			Session:            Session{PID: 1042, AgentPID: 1043, Tool: "vibe", Name: "Example session", Title: title},
			RootStarted:        "root",
			NamingAgentStarted: "agent",
		}
		watchApplyNameRecord(&s, names, true)
		if s.Name != "Example" {
			t.Fatalf("title %q reverted renamed session to %q, want Example", title, s.Name)
		}
	}
}
