//go:build windows

package main

import "testing"

func TestCodexTypingDoesNotRequestAttention(t *testing.T) {
	for _, draft := range []string{"hello", "Do you want to try this?", "Allow access", "Thinking about this"} {
		lines := []string{"• Ready.", "› " + draft, "  GPT-6-Sol high · Context 50% left"}
		state := guessState("codex", lines)
		phase, _ := watchPhase("codex", lines, state)
		if state != "idle" || phase != "idle" {
			t.Fatalf("draft %q: state=%s phase=%s", draft, state, phase)
		}
		lines[0] = "• Which option should I use?"
		if phase, _ := watchPhase("codex", lines, guessState("codex", lines)); phase != "question" {
			t.Fatalf("draft hid assistant question: %s", phase)
		}
		lines[0] = "Do you want to allow this command? (y/n)"
		if state := guessState("codex", lines); state != "prompt" {
			t.Fatalf("draft hid approval request: %s", state)
		}
	}
}

func TestClaudeLiveNamedDraftWait(t *testing.T) {
	lines := []string{"✻ Churned for 6m 16s · done 15:39", "──────────────────────── Example ─", "❯ queued review request", "────────────────────────────", "admin | model | ctx 54% left", "⏵⏵ bypass permissions on"}
	if got := guessState("claude", lines); got != "idle" {
		t.Fatalf("live named draft wait: %s", got)
	}
	lines = append([]string{"✽ Thinking… (6s · esc to interrupt)"}, lines...)
	if got := guessState("claude", lines); got != "busy" {
		t.Fatalf("draft during active turn: %s", got)
	}
}

func TestIdleComposerWithTypedCharacter(t *testing.T) {
	for tool, lines := range map[string][]string{
		"claude":  {"──────── Work ─", "❯ x", "────────"},
		"codex":   {"› x", "  Custom model · Context 45% left"},
		"agy":     {"────────", "> x", "────────", "? for shortcuts"},
		"copilot": {"────────", "❯ x", "────────", "@ files"},
		"other":   {"› x"},
	} {
		s := Session{Tool: tool}
		s.classifyScreen(lines)
		if s.State != "idle" || !s.DraftPresent {
			t.Errorf("%s: state=%s draft=%v", tool, s.State, s.DraftPresent)
		}
	}
}

func TestSendDraftGuard(t *testing.T) {
	for _, tc := range []struct {
		tool  string
		lines []string
	}{
		{"claude", []string{"────────", "> x", "────────"}},
		{"codex", []string{"› Ask Codex to refactor this"}},
		{"codex", []string{"›", "  wrapped draft", "  model · Context 45% left"}},
		{"other", []string{"> x"}},
		{"copilot", copilotScreen(" x", "? help")},
	} {
		if err := guardComposerDraft(tc.tool, tc.lines); err == nil || err.Error() != "composer has a draft" {
			t.Errorf("%s: %v", tc.tool, err)
		}
	}
	if err := guardComposerDraft("codex", []string{"› Ask Codex to do anything"}); err != nil {
		t.Fatal(err)
	}
}

func TestComposerBoundaryAtLiveFooter(t *testing.T) {
	s := Session{Tool: "codex"}
	s.classifyScreen([]string{"› x", "  Working (3s · esc to interrupt)"})
	if !s.DraftPresent || s.State != "busy" {
		t.Fatalf("draft hid live footer: %+v", s)
	}
	for _, line := range []string{"$ x", "% x", `C:\project>x`} {
		s.Tool = "other"
		s.classifyScreen([]string{line})
		if !s.DraftPresent || s.State != "idle" {
			t.Errorf("%q: %+v", line, s)
		}
	}
}
