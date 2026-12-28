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
	if tool == "claude" && framed {
		markers += "!#"
	}
	for _, marker := range markers {
		if strings.HasPrefix(first, string(marker)) {
			text := strings.TrimSpace(strings.TrimPrefix(first, string(marker)))
			if text == "Ask Codex to do anything" && marker == '›' || text == "Type your message" || strings.HasPrefix(text, "Try \"") && strings.HasSuffix(text, "\"") {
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
