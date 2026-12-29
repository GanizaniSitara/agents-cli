//go:build windows

package main

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

// Hash the permission, command and choices inside the live approval box.
// Spinner frames, the token counter and movement of the selection are cosmetic.
func vibePermissionKey(lines []string) string {
	var body []string
	for _, raw := range lines {
		text := strings.TrimSpace(raw)
		if !strings.HasPrefix(text, "│") {
			if len(body) > 0 {
				return ""
			}
			continue
		}
		text = strings.TrimSpace(strings.Trim(text, "│"))
		if strings.HasPrefix(text, "Permission for ") {
			body = []string{text}
			continue
		}
		if len(body) == 0 || text == "" {
			continue
		}
		if strings.Contains(text, "Enter select") && strings.Contains(text, "Esc reject") {
			return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(body, "\n"))))
		}
		body = append(body, strings.Join(strings.Fields(strings.TrimLeft(text, "›❯ ")), " "))
	}
	return ""
}

// Vibe's ask_user_question widget parks the turn on the owner: the status
// line reads "User input required…" (braille spinner glyphs and all) and a
// framed question box replaces the composer. Both mean waiting for input,
// not working — detect them before any spinner heuristic sees the glyphs.
func vibeQuestionWait(lines []string) bool {
	for _, raw := range lines {
		text := strings.TrimSpace(raw)
		if strings.Contains(text, "User input required") {
			return true
		}
		if strings.Contains(text, "↑↓/jk navigate") && strings.Contains(text, "Enter select") {
			return true
		}
	}
	return false
}

func vibeWorkingAbove(lines []string, rule int) bool {
	start := rule - 4
	if start < 0 {
		start = 0
	}
	for _, line := range lines[start:rule] {
		if strings.Contains(line, "to interrupt") || strings.Contains(line, "Initializing…") {
			return true
		}
	}
	return false
}

func vibeModeRule(line string) bool {
	return vibeModeRuleRe.MatchString(strings.TrimSpace(line))
}

// vibeComposerRule finds the mode rule directly above a visible input prompt,
// or -1. A question or permission box replaces that prompt.
func vibeComposerRule(lines []string) int {
	for i := len(lines) - 2; i >= 0; i-- {
		if vibeModeRule(lines[i]) {
			if strings.HasPrefix(strings.TrimSpace(lines[i+1]), ">") {
				return i
			}
			return -1
		}
	}
	return -1
}

// vibeComposer reads the input field below the mode rule. A partial redraw can
// leave gaps in its bottom border, and queued messages above the rule look like
// a framed prompt, so neither the shared frame scan nor its fallback is safe.
func vibeComposer(lines []string) (composerRegion, bool) {
	rule := vibeComposerRule(lines)
	if rule < 0 {
		return composerRegion{}, false
	}
	for i := rule + 2; i < len(lines); i++ {
		// The input starts after the two-column prompt gutter. On a
		// partial redraw the border can survive in the gutter and at the
		// right edge with stale question text painted between them.
		row := strings.TrimRight(lines[i], " ")
		overpainted := strings.HasPrefix(row, " ─") && strings.HasSuffix(row, " ─")
		if text := strings.TrimSpace(row); text != "" && (strings.Trim(text, "─ ") == "" || overpainted) {
			draft, ok := composerText("vibe", lines[rule+1:i], true)
			return composerRegion{rule, i + 1, draft}, ok
		}
	}
	return composerRegion{}, false
}

var vibeKeyHints = [][]rune{
	[]rune("  ←→ questions  ↑↓/jk navigate  Enter select  Esc cancel"),
	[]rune("  ↑↓/jk navigate  Enter select  Esc cancel"),
}

// A redraw may erase only some of the hint's letters. Whatever survives is
// still in its original column, which typed text would not be.
func vibeHintRemnant(line string) bool {
	row := []rune(strings.TrimRight(line, " "))
	if len(row) == 0 {
		return false
	}
	for _, hint := range vibeKeyHints {
		match := len(row) <= len(hint)
		for i := 0; match && i < len(row); i++ {
			match = row[i] == ' ' || row[i] == hint[i]
		}
		if match {
			return true
		}
	}
	return false
}

// After an answer, Vibe can leave the question box's key hint on screen below
// the restored composer. Blank it there, keeping row positions, so it reads as
// neither an open question nor a typed draft.
func withoutStaleVibeHint(lines []string) []string {
	rule := vibeComposerRule(lines)
	if rule < 0 {
		return lines
	}
	out := append([]string(nil), lines...)
	for i := rule + 2; i < len(out); i++ {
		if vibeHintRemnant(out[i]) {
			out[i] = ""
		}
	}
	return out
}

// Current Vibe frames its composer with a named mode rule. Reuse the framed
// composer reader so a typed draft is a wait, rather than an unknown screen.
// Return empty when the frame is absent and let the shared heuristic handle
// startup logos and standalone permission dialogs.
func vibeState(lines []string) string {
	return vibeInputState(lines, false)
}

func vibeInputState(lines []string, stagedRename bool) string {
	lines = withoutStaleVibeHint(lines)
	if vibeQuestionWait(lines) {
		return "prompt"
	}
	if copilotMenu(lines) {
		return "prompt"
	}
	rule := vibeComposerRule(lines)
	if rule < 0 {
		// A todo can cover the start of the mode rule. Recognize the
		// live spinner without trusting a damaged frame for input.
		for i := len(lines) - 2; i > 0; i-- {
			if strings.HasPrefix(strings.TrimSpace(lines[i]), "▶─") &&
				strings.HasPrefix(strings.TrimSpace(lines[i+1]), ">") &&
				strings.Contains(lines[i-1], "to interrupt") {
				return "busy"
			}
		}
		return ""
	}
	// The status row directly above a visible composer is live.
	if vibeWorkingAbove(lines, rule) {
		return "busy"
	}
	composer, ok := screenComposer("vibe", lines)
	if !ok {
		return ""
	}
	if composer.draft != "" && !stagedRename {
		return "prompt"
	}
	return "idle"
}
