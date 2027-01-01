package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// A successfully applied predecessor is the only extra caption approved
// after replacement. The usual self-request allowance is for the first turn.
func (r watchNameReview) acceptsRenameTitle(title string) bool {
	if r.Sample.Tool == "agy" {
		const prefix = "Antigravity CLI · "
		reviewed := strings.TrimPrefix(r.Sample.Title, prefix)
		if reviewed != "" && reviewed == strings.TrimPrefix(title, prefix) {
			return true
		}
	}
	if r.PreviousTitle == "" {
		return r.FromSelf || title == r.Sample.Title
	}
	return title == r.Sample.Title || watchRenameTitleExpected(r.Sample.Tool, r.PreviousTitle, title, r.PreviousTitle) ||
		r.Sample.Tool == "copilot" && title == r.PreviousTitle+" - GitHub Copilot"
}

// normalizeVibeRenameRemnant removes a stale mode-rule fragment only when the
// same cells occur at the same rune column in the rule and the caret is exactly
// after the cleaned command. The raw cursor prefix is deliberately not rewritten.
func normalizeVibeRenameRemnant(frame *peekResult) *peekResult {
	if frame == nil {
		return nil
	}
	lines := frame.Lines
	for row := len(lines) - 1; row >= 1; row-- {
		if !vibeModeRule(lines[row-1]) {
			continue
		}
		prompt := strings.TrimLeft(lines[row], " ")
		if !strings.HasPrefix(prompt, ">") && !strings.HasPrefix(prompt, "/ rename ") {
			continue
		}
		input := []rune(strings.TrimRight(lines[row], " "))
		rule := []rune(lines[row-1])
		for column := 1; column < len(input); column++ {
			remnant := input[column:]
			if len(rule) < column+len(remnant) || string(rule[column:column+len(remnant)]) != string(remnant) {
				continue
			}
			candidate := strings.TrimRight(string(input[:column]), " ")
			if candidate == "" || frame.CursorRow != row+1 || frame.CursorPrefix != candidate {
				continue
			}
			out := append([]string(nil), lines...)
			out[row] = candidate
			clone := *frame
			clone.Lines = out
			return &clone
		}
		return frame
	}
	return frame
}

// Check raw rows: composerText trims each line, which loses significant spaces.
// Only join continuations at a full console edge, with prompt indentation.
func exactRenameInput(tool string, frame *peekResult, text string, cleanup bool) bool {
	if tool == "opencode" {
		return exactOpenCodeRenameInput(frame, text, cleanup)
	}
	if tool == "vibe" {
		frame = normalizeVibeRenameRemnant(frame)
	}
	lines := frame.Lines
	// Vibe renders the slash as the prompt marker in command mode.
	// Preserve the cell count and the raw cursor evidence for cleanup.
	if tool == "vibe" {
		for i := len(lines) - 2; i >= 0; i-- {
			if !strings.HasPrefix(lines[i], "───") {
				continue
			}
			if strings.HasPrefix(lines[i+1], "/ rename ") {
				lines = append([]string(nil), lines...)
				lines[i+1] = ">/" + lines[i+1][2:]
				break
			}
		}
	}
	lines = withoutQwenCursorMarker(tool, lines)
	state := watchRenameState(tool, lines)
	if tool == "vibe" && state == "prompt" {
		state = vibeInputState(lines, true)
	}
	if state != "idle" || renameMenu(tool, lines) {
		return false
	}
	c, ok := screenComposer(tool, lines)
	if !ok || c.draft == "" || pastedContentRe.MatchString(c.draft) {
		return false
	}
	first := c.start
	if agyBorder(strings.TrimSpace(lines[first])) || strings.HasPrefix(strings.TrimSpace(lines[first]), "───") {
		first++
	}
	if first >= c.end {
		return false
	}
	raw := lines[first]
	prompt := strings.TrimLeft(raw, " ")
	qwenPrompt := tool == "qwen" && strings.HasPrefix(prompt, "*")
	if !strings.HasPrefix(prompt, "❯") && !strings.HasPrefix(prompt, ">") && !strings.HasPrefix(prompt, "›") && !qwenPrompt {
		return false
	}
	_, size := utf8.DecodeRuneInString(prompt)
	body := prompt[size:]
	if strings.HasPrefix(body, " ") {
		body = body[1:]
	} else if strings.HasPrefix(body, " ") {
		body = strings.TrimPrefix(body, " ")
	}
	indent := utf8.RuneCountInString(raw[:len(raw)-len(body)])
	row := first
	for body != text {
		if !strings.HasPrefix(text, body) || body == "" || frame.Width <= 0 || utf8.RuneCountInString(lines[row]) != frame.Width {
			return false
		}
		row++
		if row >= c.end || !strings.HasPrefix(lines[row], strings.Repeat(" ", indent)) {
			return false
		}
		body += lines[row][indent:]
	}
	for i := row + 1; i < c.end; i++ {
		line := strings.TrimSpace(lines[i])
		boundary := i == c.end-1 && (agyBorder(line) || strings.HasPrefix(line, "───"))
		if tool == "vibe" && i == c.end-1 {
			boundary = boundary || vibeComposerBorderOrFooter(lines[i])
		}
		if line != "" && !boundary {
			return false
		}
	}
	if cleanup {
		cursorLine := frame.Lines[row]
		if tool == "qwen" {
			cursorLine = lines[row]
		}
		return frame.CursorRow == row+1 && frame.CursorPrefix == cursorLine
	}
	return true
}

func renameMenu(tool string, lines []string) bool {
	if copilotMenu(lines) {
		return true
	}
	if tool == "codex" && codexMenuScreen(lines) {
		return true
	}
	// agy's quota picker keeps the model label below its navigation row.
	tail := trimBlankTail(lines)
	if tool == "agy" && len(tail) > 1 {
		nav := trimBlankTail(tail[:len(tail)-1])
		return len(nav) > 0 && strings.HasPrefix(strings.TrimSpace(nav[len(nav)-1]), "Keyboard:") && copilotMenu(nav)
	}
	return false
}

var codexMenuOptionRe = regexp.MustCompile(`^›\s*\d+[.)](\s|$)`)

// codexMenuScreen reports whether the visible screen is a Codex selection
// overlay, such as the first-run "Select Reasoning Level" menu. The highlighted
// option row starts with the same › marker as the composer prompt, so without
// this check a menu can be mistaken for a live composer. Numbered options are
// already refused by screenComposer via selectedMasterChoice; this covers the
// rename path explicitly, including non-numbered overlays.
func codexMenuScreen(lines []string) bool {
	for _, l := range trimBlankTail(lines) {
		t := strings.TrimSpace(l)
		if codexMenuOptionRe.MatchString(t) {
			return true
		}
		if strings.HasPrefix(t, "Select Reasoning Level") || strings.Contains(t, "· s session ·") {
			return true
		}
	}
	return false
}

// codexStartingScreen reports whether Codex is still in first-run startup: the
// banner is visible but the model footer row that every ready screen carries is
// not. During startup the TUI can draw an idle-looking composer placeholder
// while its input loop is not yet processing keys, so input staged against it
// can never be verified on screen.
func codexStartingScreen(lines []string) bool {
	banner, footer := false, false
	for _, l := range trimBlankTail(lines) {
		t := strings.TrimSpace(l)
		if strings.Contains(t, "OpenAI Codex (v") {
			banner = true
		}
		lower := strings.ToLower(t)
		if strings.HasPrefix(lower, "gpt-") || strings.Contains(t, "for shortcuts") || strings.Contains(lower, "esc to interrupt") {
			footer = true
		}
	}
	return banner && !footer
}

var errRenameChanged = errors.New("Rename input could not be verified. Inspect the composer; unrelated or partial text was left untouched.")

// The caller has already opened CONIN$ in this helper. No subprocess or
// audit work between the final screen check and the console write. Keyboard
// input can still race the last few milliseconds; Win32 has no compare-and-write.
func checkedRenameKey(review watchNameReview, text string, cleanup bool, read func() (*peekResult, error), write func([]inputRecord) error) error {
	key := namedKeys["enter"]
	if cleanup {
		key = namedKeys["ctrl-u"]
	}
	records := keyPair(key.vk, key.ch, key.ctrl)
	frame, err := read()
	if err != nil {
		return err
	}
	if !exactRenameInput(review.Sample.Tool, frame, text, cleanup) {
		return errRenameChanged
	}
	if !cleanup && !review.stillPending() {
		return context.Canceled
	}
	return write(records)
}

func submitRename(review watchNameReview, text string, validate func() error, read func() (*peekResult, error), write func([]inputRecord) error) error {
	if !review.stillPending() {
		return context.Canceled
	}
	tool := review.Sample.Tool
	var err error
	if tool == "agy" || tool == "copilot" {
		err = write(copilotPasteRecords(text))
	} else {
		err = injectInput(write, time.Sleep, text, false)
	}
	if err != nil {
		return fmt.Errorf("Rename write uncertain; inspect the composer: %w", err)
	}
	// One Enter only. Allow delayed painting, but never retry a key after
	// submission, even if the harness has not yet acknowledged it.
	time.Sleep(enterDelay(utf8.RuneCountInString(text)))
	for attempt := 0; attempt < 12; attempt++ {
		if err = validate(); err != nil {
			return fmt.Errorf("Rename staged; inspect the composer: %w", err)
		}
		err = checkedRenameKey(review, text, false, read, write)
		if err == nil {
			return nil
		}
		if !errors.Is(err, errRenameChanged) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

func cleanupRename(review watchNameReview, text string, validate func() error, read func() (*peekResult, error), write func([]inputRecord) error) error {
	if err := validate(); err != nil {
		return err
	}
	return checkedRenameKey(review, text, true, read, write)
}
