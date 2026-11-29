package main

import (
	"regexp"
	"strings"
)

var (
	agyRunningTask   = regexp.MustCompile(`^\s*●\s+\[\d{2}:\d{2}:\d{2}\]\s+(.+?)\s+running\s*$`)
	agyTimerLabel    = regexp.MustCompile(`^(?:\d+[dhms]\s*)+\s+timer$`)
	agyLiveSpinner   = regexp.MustCompile(`(?i)^\s*[\x{2800}-\x{28FF}]\s+(?:running command|reading file|thinking|generating|working)\b`)
	agyCommandChoice = regexp.MustCompile(`^> [1-4]\. `)
	agyQuotaWarning  = regexp.MustCompile(`^⚠ Individual quota reached\.(?: Please upgrade your subscription to increase your limits\.)?(?: Resets in [0-9dhms ]+\.)?$`)
)

// AGY keeps an idle composer while background commands run. Only the live
// task strip below that composer is liveness; transcript prose is not.
func agyState(lines []string) string {
	return agyComposerState(lines, true)
}

func agyComposerState(lines []string, includeBackground bool) string {
	tail := trimBlankTail(lines)
	if copilotMenu(tail) || agyCommandApproval(tail) {
		return "prompt"
	}
	if agyBusy(tail) {
		return "busy"
	}
	for i := len(tail) - 2; i >= 0; i-- {
		if !agyBorder(tail[i]) || !strings.HasPrefix(strings.TrimSpace(tail[i+1]), ">") {
			continue
		}
		bottom := i + 2
		for bottom < len(tail) && !agyBorder(tail[bottom]) {
			bottom++
		}
		if bottom == len(tail) {
			continue
		}
		if agyQuotaBanner(tail[:i]) {
			return "error"
		}
		// A foreground progress line belongs immediately above the composer.
		if agyLiveSpinner.MatchString(watchLastOutput(tail[:i])) {
			return "busy"
		}
		if ownerQuestion.MatchString(watchLastOutput(tail[:i])) {
			return "prompt"
		}
		for _, line := range tail[bottom+1:] {
			// A scheduled wakeup stays in the task strip while the composer is idle.
			if task := agyRunningTask.FindStringSubmatch(line); includeBackground && task != nil && !agyTimerLabel.MatchString(task[1]) {
				return "busy"
			}
		}
		if draft, ok := copilotComposer(tail[i : bottom+1]); ok && draft != "" {
			return "prompt"
		}
		return "idle"
	}
	// Redraws can temporarily expose only the current spinner, with no footer.
	if agyLiveSpinner.MatchString(watchLastOutput(tail)) {
		return "busy"
	}
	// Startup trust dialogs can omit their navigation footer and composer.
	for _, line := range tail {
		if strings.HasPrefix(strings.TrimSpace(line), "> Yes,") {
			return "prompt"
		}
	}
	return "unknown"
}

// Inspect only the final output block above the live composer. The banner
// can wrap, and AGY normally prints an Error ID on the following line.
func agyQuotaBanner(output []string) bool {
	block := trimBlankTail(output)
	if len(block) > 0 && strings.HasPrefix(strings.TrimSpace(block[len(block)-1]), "Error ID:") {
		block = trimBlankTail(block[:len(block)-1])
	}
	for i := len(block) - 1; i >= 0; i-- {
		line := strings.TrimSpace(block[i])
		if strings.HasPrefix(line, "⚠ Individual quota reached.") {
			return agyQuotaWarning.MatchString(strings.Join(strings.Fields(strings.Join(block[i:], " ")), " "))
		}
		if line == "" || agyBorder(line) || strings.HasPrefix(line, ">") {
			break
		}
	}
	return false
}

// Command approval uses a navigation/amend footer rather than Enter/Confirm.
// Its final Esc-to-cancel row is also used while working, so inspect the live
// dialog before treating that row as progress. Historical menus lack this
// adjacent live footer and must not hold a completed session in needs input.
func agyCommandApproval(tail []string) bool {
	if len(tail) < 3 || !agyBusy(tail) {
		return false
	}
	nav := len(tail) - 2
	for nav >= 0 && strings.TrimSpace(tail[nav]) == "" {
		nav--
	}
	if nav < 0 || !strings.HasPrefix(strings.ToLower(strings.TrimSpace(tail[nav])), "↑/↓ navigate · tab amend") {
		return false
	}
	question, selection := false, false
	for i := nav - 1; i >= 0 && i >= nav-24; i-- {
		text := strings.TrimSpace(tail[i])
		if agyBorder(text) {
			break
		}
		question = question || text == "Run this command?"
		selection = selection || agyCommandChoice.MatchString(text)
	}
	return question && selection
}

func agyBorder(line string) bool {
	text := strings.TrimSpace(line)
	return len([]rune(text)) >= 3 && strings.Trim(text, "─━") == ""
}
