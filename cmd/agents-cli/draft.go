//go:build windows

package main

import (
	"errors"
	"strings"
)

// Rows [start,end) belong to the input field, including its frame when present.
type composerRegion struct {
	start, end int
	draft      string
}

func screenComposer(tool string, lines []string) (composerRegion, bool) {
	if tool == "opencode" {
		return opencodeComposer(lines)
	}
	if tool == "vibe" {
		lines = withoutStaleVibeHint(lines)
		if composer, ok := vibeComposer(lines); ok {
			return composer, true
		}
	}
	tail := trimBlankTail(lines)
	bottom := -1
	for i := len(tail) - 1; i >= 0; i-- {
		line := strings.TrimSpace(tail[i])
		isTopClaudeBorder := tool == "claude" && bottom > i+1 && strings.HasPrefix(line, "─") && strings.HasSuffix(line, "─") && strings.Count(line, "─") >= 2
		if !agyBorder(line) && !(strings.HasPrefix(line, "───") && strings.HasSuffix(line, "─")) && !isTopClaudeBorder {
			continue
		}
		if bottom > i+1 {
			if draft, ok := composerText(tool, tail[i+1:bottom], true); ok {
				return composerRegion{i, bottom + 1, draft}, true
			}
		}
		bottom = i
	}
	if tool == "agy" || tool == "copilot" {
		return composerRegion{}, false
	}
	end := len(tail)
	for i := len(tail) - 1; i >= 0; i-- {
		line := strings.TrimSpace(tail[i])
		if tool == "codex" && i == len(tail)-1 && strings.EqualFold(line, "tab to queue message") {
			end = i
			continue
		}
		if draft, ok := composerText(tool, tail[i:end], false); ok {
			if selectedMasterChoice.MatchString(line) {
				break
			}
			return composerRegion{i, end, draft}, true
		}
		if watchContext([]string{line}) != "" || strings.HasPrefix(strings.ToLower(line), "gpt-") || strings.Contains(line, "for shortcuts") || strings.Contains(strings.ToLower(line), "esc to interrupt") {
			end = i
			continue
		}
		if line != "" && !strings.HasPrefix(tail[i], "  ") {
			break
		}
	}
	return composerRegion{}, false
}

// Qwen paints a space and zero-width cursor marker at the end of an input row
// while CursorPrefix stops before both. Return a comparison copy without them.
func withoutQwenCursorMarker(tool string, lines []string) []string {
	if tool != "qwen" {
		return lines
	}
	out := append([]string(nil), lines...)
	for i := range out {
		out[i] = strings.TrimSuffix(out[i], " \u200b")
		out[i] = strings.TrimSuffix(out[i], "\u200b")
	}
	return out
}

// OpenCode's composer is a five-row frame: three input rows, a mode row and
// a bottom border. The live input is the middle input row; the other two are
// included in the draft check so a multiline draft is never overwritten.
func opencodeComposer(lines []string) (composerRegion, bool) {
	composer, _, ok := opencodeComposerFrame(lines)
	return composer, ok
}

func opencodeComposerFrame(lines []string) (composerRegion, string, bool) {
	tail := trimBlankTail(lines)
	for i := len(tail) - 5; i >= 0; i-- {
		modeIndent, mode, ok := opencodeBarRow(tail[i+3])
		if !ok || !strings.Contains(mode, " · ") || !opencodeBottomBorder(tail[i+4], modeIndent) {
			continue
		}
		topIndent, top, topOK := opencodeBarRow(tail[i])
		inputIndent, input, inputOK := opencodeBarRow(tail[i+1])
		bottomIndent, bottom, bottomOK := opencodeBarRow(tail[i+2])
		if !topOK || !inputOK || !bottomOK || topIndent != modeIndent || inputIndent != modeIndent || bottomIndent != modeIndent {
			continue
		}
		raw := input
		if opencodePlaceholder(input) {
			input = ""
		}
		parts := make([]string, 0, 3)
		for _, text := range []string{top, input, bottom} {
			if text != "" {
				parts = append(parts, text)
			}
		}
		return composerRegion{i, i + 5, strings.Join(parts, "\n")}, raw, true
	}
	return composerRegion{}, "", false
}

func opencodeBarRow(line string) (int, string, bool) {
	trimmed := strings.TrimLeft(line, " ")
	indent := len(line) - len(trimmed)
	if !strings.HasPrefix(trimmed, "┃") {
		return 0, "", false
	}
	return indent, strings.TrimSpace(strings.TrimPrefix(trimmed, "┃")), true
}

func opencodeBottomBorder(line string, indent int) bool {
	if indent < 0 || len(line) < indent || line[:indent] != strings.Repeat(" ", indent) {
		return false
	}
	row := strings.TrimPrefix(line[indent:], "╹")
	if row == line[indent:] || !strings.Contains(row, "▀") {
		return false
	}
	for _, r := range row {
		if r != '▀' && r != ' ' {
			return false
		}
	}
	return true
}

func opencodePlaceholder(text string) bool {
	return strings.HasPrefix(text, `Ask anything... "`) && strings.HasSuffix(text, `"`)
}

func opencodeComposerPlaceholder(lines []string) bool {
	composer, raw, ok := opencodeComposerFrame(lines)
	return ok && composer.draft == "" && opencodePlaceholder(raw)
}

func composerText(tool string, rows []string, framed bool) (string, bool) {
	first := strings.TrimSpace(rows[0])
	markers := ">›❯"
	if tool == "other" {
		markers += "$%"
		// cmd.exe uses the working directory as part of its prompt.
		if path, text, found := strings.Cut(first, ">"); found && len(path) >= 3 && path[1:3] == ":\\" {
			first = ">" + text
		}
	}
	if tool == "codex" {
		markers = "›"
	}
	if tool == "qwen" {
		markers = "*>›❯"
	}
	if tool == "claude" && framed {
		markers += "!#"
	}
	for _, marker := range markers {
		if strings.HasPrefix(first, string(marker)) {
			text := strings.TrimSpace(strings.TrimPrefix(first, string(marker)))
			emptyPlaceholder := text == "Type your message" || tool == "qwen" &&
				(text == "Type your message or @path/to/file" || text == "Type your request, or /usage")
			if text == "Ask Codex to do anything" && marker == '›' || emptyPlaceholder || strings.HasPrefix(text, "Try \"") && strings.HasSuffix(text, "\"") {
				text = ""
			}
			parts := []string{text}
			for _, row := range rows[1:] {
				parts = append(parts, strings.TrimSpace(row))
			}
			return strings.TrimSpace(strings.Join(parts, "\n")), true
		}
	}
	return "", false
}

func codexComposerState(lines []string) string {
	if _, ok := screenComposer("codex", lines); ok {
		return "idle"
	}
	return ""
}

func withoutCodexDraft(lines []string) []string {
	if c, ok := screenComposer("codex", lines); ok {
		return lines[:c.start]
	}
	return lines
}

// guardScreenDraft also uses the caret and text colour, which plain lines lack.
func guardScreenDraft(tool string, r *peekResult) error {
	if tool == "claude" && claudeSuggestionOnly(r) {
		return nil
	}
	return guardComposerDraft(tool, r.Lines)
}

// Claude's suggested next message is wholly grey with the caret before it, and
// disappears when input arrives. Anything else in the composer is a draft.
func claudeSuggestionOnly(r *peekResult) bool {
	draft, row, ok := claudeRenameFrame(r.Lines)
	return ok && draft != "" && row == r.ComposerStartRow && r.ComposerDim && !strings.Contains(draft, "\n")
}

func guardComposerDraft(tool string, lines []string) error {
	composer, ok := screenComposer(tool, lines)
	if ok && composer.draft != "" {
		return errors.New("composer has a draft")
	}
	if !ok && guessState(tool, lines) != "prompt" {
		return errors.New("cannot verify an empty composer")
	}
	return nil
}
