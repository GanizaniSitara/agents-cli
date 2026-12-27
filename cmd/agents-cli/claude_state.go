//go:build windows

package main

import (
	"regexp"
	"strings"
)

var claudeChoice = regexp.MustCompile(`(?m)^\s*[>❯›]?\s*[1-9]\.\s+`)
var claudeCmdPrompt = regexp.MustCompile(`(?i)^[a-z]:\\[^<>]*>$`)

// A turn that ended while shell, monitor or agent work continues in the
// background: the done line carries a marker ("✻ Sautéed for 25s · done 11:41
// · 1 shell still running"), and the status footer keeps its "· N shells"
// segment once "esc to interrupt" is gone. watchPhase reads this for the
// watcher only; guessState keeps returning "idle" so callers that read it as
// "the composer can take input" (rename, send verification) are unaffected.
var (
	claudeShortSpinner   = regexp.MustCompile(`^[✢✳✶✻✽✺·✦✧] [[:alpha:]][[:alpha:] -]*…\s*$`)
	claudeDoneLineRe     = regexp.MustCompile(`· done \d{1,2}:\d{2}(?:\s*·\s*(.+?))?\s*$`)
	claudeStillRunningRe = regexp.MustCompile(`^\d+ (?:shell|monitor|agent)s?(?:, \d+ (?:shell|monitor|agent)s?)* still running$`)
	claudeFooterWorkRe   = regexp.MustCompile(`^⏵[^·]*· (\d+ (?:shell|monitor)s?(?:, \d+ (?:shell|monitor)s?)*) ·`)
)

// A session low on context shows a right-aligned notice ("auto-compact next")
// between the done line and the composer. It is not output.
var claudeCompactNotice = regexp.MustCompile(`^\s{20,}.*auto-compact|^auto-compact next$`)

// claudeBackgroundWork returns the still-running marker of the latest turn,
// e.g. "1 shell still running", or "" when the latest turn ended with nothing
// left running. Only the newest done line counts; an older marker above a
// newer input is history.
func claudeBackgroundWork(lines []string) string {
	tail := trimBlankTail(lines)
	signals := tail
	if composer, present := screenComposer("claude", tail); present {
		signals = append(append([]string(nil), tail[:composer.start]...), tail[composer.end:]...)
	}
	for i := len(signals) - 1; i >= 0; i-- {
		line := strings.TrimSpace(signals[i])
		if line == "" {
			continue
		}
		if m := claudeDoneLineRe.FindStringSubmatch(line); m != nil {
			if m[1] != "" && claudeStillRunningRe.MatchString(m[1]) {
				return m[1]
			}
			return ""
		}
		if m := claudeFooterWorkRe.FindStringSubmatch(line); m != nil {
			return m[1] + " still running"
		}
		if strings.HasPrefix(line, "❯") || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "›") {
			// A newer input started above; nothing below it has finished.
			return ""
		}
	}
	return ""
}

// The composer can contain a queued draft during a running turn. Its text is
// neither an approval request nor evidence of activity.
func claudeState(lines []string) string {
	tail := trimBlankTail(lines)
	// The host can overwrite just the left side of the old TUI footer.
	// A later composer or spinner belongs to a new turn in the same console.
	for i := len(tail) - 1; i >= 0; i-- {
		line := strings.TrimSpace(tail[i])
		if strings.HasPrefix(strings.ToLower(line), "[session ended") ||
			(i == len(tail)-1 && claudeCmdPrompt.MatchString(line)) {
			return "ended"
		}
		if spinnerRe.MatchString(line) || strings.HasPrefix(line, "❯") || strings.HasPrefix(line, ">") {
			break
		}
	}
	composer, present := screenComposer("claude", tail)
	signals := tail
	if present {
		signals = append(append([]string(nil), tail[:composer.start]...), tail[composer.end:]...)
	}
	if len(signals) > 24 {
		signals = signals[len(signals)-24:]
	}
	joined := strings.Join(signals, "\n")
	// A live choice dialog still needs attention even if a spinner remains.
	if !present && promptRe.MatchString(joined) && claudeChoice.MatchString(joined) {
		return "prompt"
	}
	// A queued draft can repaint alongside the previous done footer while
	// the current spinner still offers its interrupt control.
	if present && composer.draft != "" && strings.Contains(joined, "esc to interrupt") {
		return "busy"
	}
	for i := len(signals) - 1; i >= 0; i-- {
		line := strings.TrimSpace(signals[i])
		if strings.HasPrefix(line, "✻ ") && claudeDoneLineRe.MatchString(line) {
			break
		}
		if spinnerRe.MatchString(line) || claudeShortSpinner.MatchString(line) {
			return "busy"
		}
	}
	if present {
		return "idle"
	}
	if promptRe.MatchString(joined) {
		return "prompt"
	}
	for _, line := range signals {
		if idleRe.MatchString(strings.TrimSpace(line)) {
			return "idle"
		}
	}
	return "unknown"
}
