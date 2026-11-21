package main

import (
	"regexp"
	"strings"
)

var claudeChoice = regexp.MustCompile(`(?m)^\s*[>❯›]?\s*[1-9]\.\s+`)

// The composer can contain a queued draft during a running turn. Its text is
// neither an approval request nor evidence of activity.
func claudeState(lines []string) string {
	tail := trimBlankTail(lines)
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
	if spinnerRe.MatchString(joined) {
		return "busy"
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
