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
	text := strings.TrimSpace(line)
	return strings.HasPrefix(text, "─") && (strings.Contains(text, "accept edits") || strings.Contains(text, "auto-approve") || strings.Contains(text, "auto approve") || strings.Contains(text, "smart-approve"))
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
		text := strings.TrimSpace(out[i])
		if (strings.HasPrefix(text, "↑↓/jk navigate") || strings.HasPrefix(text, "←→ questions")) && strings.HasSuffix(text, "Esc cancel") {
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
	// The status row directly above a visible composer is live, even when a
	// partial redraw has broken the frame below it.
	if rule := vibeComposerRule(lines); rule >= 0 && vibeWorkingAbove(lines, rule) {
		return "busy"
	}
	normalized := append([]string(nil), trimBlankTail(lines)...)
	top := -1
	for i, line := range normalized {
		if vibeModeRule(line) {
			normalized[i] = "────────"
			top = i
		}
	}
	if top < 0 {
		return ""
	}
	draft, ok := copilotComposer(normalized)
	if !ok {
		return ""
	}
	if vibeWorkingAbove(normalized, top) {
		return "busy"
	}
	if draft != "" && !stagedRename {
		return "prompt"
	}
	return "idle"
}
