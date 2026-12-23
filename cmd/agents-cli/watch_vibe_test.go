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
