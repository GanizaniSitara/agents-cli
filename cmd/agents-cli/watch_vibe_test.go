//go:build windows

package main

import "testing"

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
