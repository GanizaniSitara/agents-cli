//go:build windows

package main

import (
	"strings"
	"testing"
)

// The low-context notice sits between the done line and the composer. It must
// not hide a finished turn or the question the turn ended with.
func TestClaudeCompactNoticeKeepsFinishedTurn(t *testing.T) {
	screen := func(message, done, footer string) []string {
		return []string{
			"● " + message,
			"",
			done,
			strings.Repeat(" ", 110) + "auto-compact next",
			strings.Repeat("─", 110) + " EXAMPLE ─",
			"❯ ",
			strings.Repeat("─", 121),
			"  admin | Opus 5.6 | ctx 8% left",
			footer,
		}
	}
	working := screen("All the checks passed.", "✻ Baked for 3s · done 22:51 · 1 shell, 1 monitor still running",
		"  ⏵⏵ auto mode on · 1 shell, 1 monitor · ← 13 agents · ↓ to manage")
	plain := screen("All the checks passed.", "✻ Cooked for 29m 4s · done 22:51",
		"  ⏵⏵ auto mode on (shift+tab to cycle) · ← 13 agents")
	for lines, reason := range map[*[]string]string{&working: "1 shell, 1 monitor still running", &plain: "finished"} {
		state := guessState("claude", *lines)
		phase, got := watchPhase("claude", *lines, state)
		if state != "idle" || phase != "finished" || got != reason {
			t.Errorf("state %q phase %q reason %q, want idle/finished/%q", state, phase, got, reason)
		}
	}
	question := screen("Shall I install it?", "✻ Cooked for 29m 4s · done 22:51", "  ⏵⏵ auto mode on · ← 13 agents")
	if !feedAsk(question) {
		t.Error("the notice hid the question")
	}
	// Ordinary output that mentions the word is not the notice.
	for _, line := range []string{
		"● The session will auto-compact next time.",
		strings.Repeat(" ", 24) + "enable auto-compact in settings",
	} {
		if claudeCompactNotice.MatchString(line) {
			t.Errorf("output %q taken for the notice", line)
		}
	}
}
