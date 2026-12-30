//go:build windows

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	vibeSubagentsFooterRe = regexp.MustCompile(`^\d+\s+subagents?\s+(?:waiting|running)\b`)
	vibeSequenceTailRe    = regexp.MustCompile(`"sequence"\s*:\s*(\d+)`)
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

func vibeComposerBorderOrFooter(raw string) bool {
	row := strings.TrimRight(raw, " ")
	text := strings.TrimSpace(row)
	if text == "" {
		return false
	}
	if strings.Trim(text, "─━ ") == "" {
		return true
	}
	// The input starts after the two-column prompt gutter. On a partial
	// redraw the border can survive at column 0 or 1 and at the right edge
	// with stale text painted between them, or be replaced by a leftover
	// dialog frame or Vibe's footer row.
	if (strings.HasPrefix(row, "─") || strings.HasPrefix(row, " ─")) && strings.HasSuffix(row, "─") {
		return true
	}
	if !strings.HasPrefix(row, "  ") {
		if (strings.HasPrefix(text, "│") && strings.HasSuffix(text, "│")) ||
			(strings.HasPrefix(text, "└") && strings.HasSuffix(text, "┘")) {
			return true
		}
		if strings.Contains(row, "usage ") && strings.Contains(row, " · ctx ") {
			return true
		}
		if vibeSubagentsFooterRe.MatchString(text) {
			return true
		}
	}
	return false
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
		if vibeComposerBorderOrFooter(lines[i]) {
			draft, ok := composerText("vibe", lines[rule+1:i], true)
			return composerRegion{rule, i + 1, draft}, ok
		}
	}
	return composerRegion{}, false
}

var vibeKeyHints = [][]rune{
	[]rune("  ←→ questions  ↑↓/jk navigate  Enter select  Esc cancel"),
	[]rune("  ↑↓/jk navigate  Enter select  Esc cancel"),
	[]rune("  ↑↓/jk navigate  Enter select  Esc reject"),
}

// A redraw may erase only some of the hint's letters, or leave the framed
// bottom row of an answered question/permission box under a restored composer.
func vibeHintRemnant(line string) bool {
	trimmed := strings.Trim(strings.TrimSpace(line), "│─ ")
	if strings.Contains(trimmed, "↑↓/jk navigate") && strings.Contains(trimmed, "Enter select") {
		return true
	}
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

// After an answer or scroll, Vibe can leave the dialog's key hint on screen
// below the restored composer or leave its mode rule's right-aligned model tag
// on the ">" row. Clean those remnants while preserving row positions.
func withoutStaleVibeHint(lines []string) []string {
	rule := vibeComposerRule(lines)
	if rule < 0 {
		return lines
	}
	out := append([]string(nil), lines...)
	if prompt := strings.TrimLeft(out[rule+1], " "); strings.HasPrefix(prompt, ">        ") {
		if tail := strings.TrimSpace(prompt[1:]); tail != "" && strings.Contains(out[rule], tail) {
			out[rule+1] = ">"
		}
	}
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
	rule := vibeComposerRule(lines)
	above := lines
	if rule >= 0 {
		above = lines[:rule]
	}
	if vibeQuestionWait(above) {
		return "prompt"
	}
	if rule < 0 && copilotMenu(lines) {
		return "prompt"
	}
	if rule < 0 {
		// A todo or partial redraw can obscure the mode rule. Recognize the
		// live status rows above ">" without trusting a damaged frame for input.
		for i := len(lines) - 2; i > 0; i-- {
			if strings.HasPrefix(strings.TrimSpace(lines[i+1]), ">") &&
				vibeWorkingAbove(lines, i) {
				return "busy"
			}
		}
		return ""
	}
	// The status rows directly above a visible composer are live.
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

func vibeBlockingDialog(lines []string) bool {
	cleaned := withoutStaleVibeHint(lines)
	if rule := vibeComposerRule(cleaned); rule >= 0 {
		return vibeQuestionWait(cleaned[:rule])
	}
	return vibeQuestionWait(cleaned) || vibePermissionKey(cleaned) != "" || copilotMenu(cleaned)
}

// vibeReconcileState combines screen classification with Vibe's live console
// caption (vibe-rs prefixes ">> " while running and "? " / " - Action Required"
// while blocked on a callback) and its unified session journal status on disk.
func vibeReconcileState(state string, draftPresent bool, title string, lines []string, journalStatus string) (string, bool) {
	t := strings.TrimSpace(title)
	if strings.HasPrefix(t, ">> ") {
		return "busy", false
	}
	if strings.HasPrefix(t, "? ") || strings.HasSuffix(t, " - Action Required") {
		return "prompt", draftPresent
	}
	journalIdle := journalStatus == "idle" || journalStatus == "failed" || journalStatus == "archived"
	titleDone := strings.HasSuffix(t, " - Task Complete") || strings.HasSuffix(t, " - Task failed")
	if (journalIdle || titleDone) && state == "busy" {
		// Vibe can leave a frozen "Generating… (... to interrupt)" line on
		// screen after a turn finishes (for example beside its survey prompt).
		if draftPresent {
			return "prompt", true
		}
		return "idle", false
	}
	if journalStatus == "running" && state != "busy" && !vibeBlockingDialog(lines) {
		return "busy", false
	}
	return state, draftPresent
}

func vibeSessionStatus(agentPID uint32, procs procMap) string {
	if agentPID == 0 {
		return ""
	}
	profile, id := vibeActiveSession(agentPID, procs)
	return vibeUnifiedSessionStatus(profile, id)
}

func vibeUnifiedSessionStatus(profile, id string) string {
	if profile == "" || id == "" {
		return ""
	}
	udir := filepath.Join(profile, "logs", "session", "unified", id)
	var cur struct {
		Generation       string `json:"generation"`
		SnapshotSequence int64  `json:"snapshot_sequence"`
	}
	if b, err := os.ReadFile(filepath.Join(udir, "CURRENT")); err == nil {
		_ = json.Unmarshal(b, &cur)
	}
	if entries, err := os.ReadDir(filepath.Join(udir, "journal")); err == nil {
		for i := len(entries) - 1; i >= 0; i-- {
			name := entries[i].Name()
			if entries[i].IsDir() || !strings.HasSuffix(name, ".jsonl") {
				continue
			}
			info, err := entries[i].Info()
			if err != nil || info.Size() == 0 {
				continue
			}
			if status, seq := vibeJournalTailStatus(filepath.Join(udir, "journal", name)); status != "" {
				if cur.Generation == "" || seq >= cur.SnapshotSequence {
					return status
				}
			}
			break
		}
	}
	if cur.Generation != "" {
		if b, err := os.ReadFile(filepath.Join(udir, "generations", cur.Generation, "projection-state.json")); err == nil {
			var ps struct {
				Snapshot struct {
					Session struct {
						Status struct {
							Type string `json:"type"`
						} `json:"status"`
					} `json:"session"`
				} `json:"snapshot"`
			}
			if json.Unmarshal(b, &ps) == nil {
				return ps.Snapshot.Session.Status.Type
			}
		}
	}
	return ""
}

func vibeJournalTailStatus(path string) (string, int64) {
	tail := subscriptionFileTail(path, 256<<10)
	if len(tail) == 0 {
		return "", 0
	}
	marker := []byte(`{"op":"set_envelope","state":`)
	lines := bytes.Split(tail, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 || !bytes.Contains(line, marker) {
			continue
		}
		var rec struct {
			Sequence int64 `json:"sequence"`
			Payload  struct {
				Delta []struct {
					Op    string `json:"op"`
					State struct {
						Session struct {
							Status struct {
								Type string `json:"type"`
							} `json:"status"`
						} `json:"session"`
					} `json:"state"`
				} `json:"delta"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &rec) == nil {
			status := ""
			for _, d := range rec.Payload.Delta {
				if d.Op == "set_envelope" && d.State.Session.Status.Type != "" {
					status = d.State.Session.Status.Type
				}
			}
			if status != "" {
				return status, rec.Sequence
			}
		}
		if idx := bytes.LastIndex(line, marker); idx >= 0 {
			var env struct {
				Op    string `json:"op"`
				State struct {
					Session struct {
						Status struct {
							Type string `json:"type"`
						} `json:"status"`
					} `json:"session"`
				} `json:"state"`
			}
			if json.NewDecoder(bytes.NewReader(line[idx:])).Decode(&env) == nil && env.State.Session.Status.Type != "" {
				var seq int64
				if m := vibeSequenceTailRe.FindSubmatch(line[idx:]); m != nil {
					seq, _ = strconv.ParseInt(string(m[1]), 10, 64)
				}
				return env.State.Session.Status.Type, seq
			}
		}
	}
	return "", 0
}
