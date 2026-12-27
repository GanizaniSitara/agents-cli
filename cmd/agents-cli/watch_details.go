//go:build windows

package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type watchAgents struct {
	Total   *int   `json:"total,omitempty"`
	Running *int   `json:"running,omitempty"`
	Source  string `json:"source"`
}

var (
	contextRemaining      = regexp.MustCompile(`(?i)\b(?:context|ctx)\s+(\d{1,3})%\s+left\b|\b(\d{1,3})%\s+(?:context|ctx)\s+left\b`)
	agentFraction         = regexp.MustCompile(`(?i)\b(\d+)\s*/\s*(\d+)\s+(?:sub-?agents?|agents?)\s+running\b`)
	agentTotal            = regexp.MustCompile(`(?i)\b(\d+)\s+(?:sub-?agents?|agents?)\b`)
	agentRunning          = regexp.MustCompile(`(?i)\b(\d+)\s+(?:sub-?agents?|agents?)\s+(?:still\s+)?running\b|\b(\d+)\s+running\s+(?:sub-?agents?|agents?)\b`)
	agentSummary          = regexp.MustCompile(`(?i)\bagents?:?\s+(\d+)\s*\(\s*(\d+)\s+running\s*\)`)
	quotaAlert            = regexp.MustCompile(`(?i)^(?:you(?:'ve|’ve) (?:hit|reached) (?:your |the )?(?:usage|rate|weekly|monthly|session|token|credit) limit|you(?:'re|’re) out of (?:usage|credits|tokens)|(?:usage|rate|weekly|monthly|session|token|credit) limit (?:reached|exceeded)|quota (?:exceeded|exhausted)|out of quota|insufficient credits)`)
	completionBanner      = regexp.MustCompile(`(?i)^(?:task (?:complete|completed)|all done|completed successfully|work complete)[.!]?$`)
	codexCompletionFooter = regexp.MustCompile(`^Worked for (?:[0-9]+[hms] *)+ • [0-9]{2}:[0-9]{2}$`)
	policyBlock           = regexp.MustCompile(`(?i)^(?:(?:this |the )?(?:request|command|tool|action|operation|execution|model) (?:is |was |has been )?(?:blocked|denied|disallowed|not allowed|disabled).{0,100}\bpolicy\b|(?:blocked|denied|disallowed) by (?:your |the |an? )?(?:(?:organization|organisation|enterprise|security|admin|administrator)\S* )?policy\b|policy (?:violation|denied|blocked)\b)`)
	quotaExhausted        = regexp.MustCompile(`(?i)^(?:you have (?:exhausted|exceeded) (?:your |the )?(?:premium |monthly |weekly |daily )?(?:requests?|usage|credits?|tokens?|quota)\b|you have reached (?:your |the )?(?:premium |monthly |weekly |daily )?(?:request|usage|credit|token) (?:limit|quota)\b|you(?:'ve|’ve) hit your limit\b|you have no (?:premium requests|credits|tokens) left\b|(?:no|not enough) (?:remaining )?(?:credits|tokens|premium requests)\b|(?:premium )?request (?:limit|quota) (?:reached|exceeded|exhausted)\b)`)
	ownerQuestion         = regexp.MustCompile(`(?i)\b(?:do you|would you|could (?:you|i|we)|can (?:you|i|we)|may (?:i|we)|should (?:i|we)|shall (?:i|we)|which|what|how|when|where|who|does (?:that|this)|is (?:it|that|this)|are you)\b[^?]*\?`)
)

func watchContext(lines []string) string {
	tail := trimBlankTail(lines)
	for i := len(tail) - 1; i >= 0 && i >= len(tail)-3; i-- {
		text := strings.TrimSpace(tail[i])
		if strings.HasPrefix(text, "›") || strings.HasPrefix(text, "❯") || strings.HasPrefix(text, ">") {
			continue
		}
		if !strings.Contains(text, " · ") && !strings.Contains(text, " | ") {
			continue
		}
		if match := contextRemaining.FindStringSubmatch(text); match != nil {
			value := firstNonEmpty(match[1], match[2])
			if n, _ := strconv.Atoi(value); n <= 100 {
				return value + "% left"
			}
		}
	}
	return ""
}

func agentNumber(s string) *int { n, _ := strconv.Atoi(s); return &n }

// Only live footer summaries and explicitly labelled task panels are counts.
// History rows such as Codex's "Waiting for N agents" are never liveness.
func watchAgentDetails(tool string, lines []string) watchAgents {
	result := watchAgents{Source: "not shown"}
	if tool != "claude" && tool != "codex" && tool != "copilot" {
		return result
	}
	tail := trimBlankTail(lines)
	start := len(tail) - 3
	if start < 0 {
		start = 0
	}
	footer := tail[start:]
	if tool == "copilot" {
		footer = copilotLiveFooter(tail)
	}
	for _, line := range footer {
		text := strings.TrimSpace(line)
		if strings.HasPrefix(text, `"`) || strings.HasPrefix(text, "• ") || strings.HasPrefix(text, "● ") || strings.HasPrefix(text, "❯") || strings.HasPrefix(text, "›") {
			continue
		}
		if m := agentFraction.FindStringSubmatch(text); m != nil {
			return watchAgents{Total: agentNumber(m[2]), Running: agentNumber(m[1]), Source: "footer"}
		}
		if m := agentSummary.FindStringSubmatch(text); m != nil {
			return watchAgents{Total: agentNumber(m[1]), Running: agentNumber(m[2]), Source: "footer"}
		}
		if m := agentRunning.FindStringSubmatch(text); m != nil {
			n := firstNonEmpty(m[1], m[2])
			result.Running = agentNumber(n)
			result.Source = "footer"
		} else if m := agentTotal.FindStringSubmatch(text); m != nil {
			result.Total = agentNumber(m[1])
			result.Source = "footer (running not shown)"
		}
	}
	if result.Total != nil || result.Running != nil {
		return result
	}
	if tool == "copilot" {
		if _, ok := copilotComposer(tail); ok || !copilotMenu(tail) {
			tail = footer
		}
	} // task panels in transcript history are not live evidence
	panel := -1
	for i, line := range tail {
		text := strings.ToLower(strings.Trim(strings.TrimSpace(line), "╭╮╰╯│─ "))
		if text == "background tasks" || text == "subagents" || text == "running agents" {
			panel = i
		}
	}
	if panel < 0 {
		return result
	}
	total, running := 0, 0
	for _, line := range tail[panel+1:] {
		text := strings.ToLower(strings.TrimSpace(line))
		if !strings.Contains(text, "agent ") && !strings.Contains(text, "[agent]") {
			continue
		}
		if strings.Contains(text, "[running]") || strings.Contains(text, "[pending]") {
			total++
			running++
		} else if strings.Contains(text, "[completed]") || strings.Contains(text, "[done]") || strings.Contains(text, "[failed]") || strings.Contains(text, "[stopped]") {
			total++
		}
	}
	if total > 0 {
		return watchAgents{Total: &total, Running: &running, Source: "visible task rows"}
	}
	return result
}

func (a watchAgents) label() string {
	if a.Total == nil && a.Running == nil {
		return "agents: unknown"
	}
	if a.Running != nil {
		if a.Total != nil {
			return fmt.Sprintf("agents: %d/%d running", *a.Running, *a.Total)
		}
		return fmt.Sprintf("agents: %d running", *a.Running)
	}
	return fmt.Sprintf("agents: ?/%d running", *a.Total)
}

func watchRowActivity(s watchSample) string {
	if s.Phase == "finished" && strings.HasSuffix(s.Reason, " still running") {
		return s.Reason
	}
	if s.Phase == "active" && s.Working {
		return "working | " + s.Agents.label()
	}
	return s.Agents.label()
}

// Bare idle is deliberately distinct from an explicit completion. Each TUI
// can also use its empty composer after asking a natural-language question.
func watchPhase(tool string, lines []string, state string) (string, string) {
	if state == "ended" {
		return "ended", "ENDED"
	}
	if tool == "agy" && state == "error" {
		return "error", "usage limit / quota"
	}
	if tool == "codex" {
		// A Codex quota banner can wrap across console rows. Inspect the
		// final paragraph above the composer so an older banner stays history.
		tail := trimBlankTail(lines)
		for i := len(tail) - 1; i >= 0; i-- {
			if !strings.HasPrefix(strings.TrimSpace(tail[i]), "›") {
				continue
			}
			j := i - 1
			for j >= 0 && (strings.TrimSpace(tail[j]) == "" || strings.HasPrefix(strings.TrimSpace(tail[j]), "───")) {
				j--
			}
			for ; j >= 0; j-- {
				line := strings.TrimSpace(tail[j])
				if line == "" || strings.HasPrefix(line, "›") || strings.HasPrefix(line, "•") {
					break
				}
				if strings.HasPrefix(line, "■") {
					if quotaAlert.MatchString(strings.TrimSpace(strings.TrimPrefix(line, "■"))) {
						return "error", "usage limit / quota"
					}
					break
				}
			}
			break
		}
		if count, working := codexQueuedQuestions(lines); count > 0 {
			if working {
				return "waiting", "question to answer; still working"
			}
			return "waiting", "question to answer"
		}
	}
	tail := trimBlankTail(lines)
	latest := strings.Trim(strings.TrimSpace(watchLastOutput(tail)), "│ ║!✕×■⚠")
	for _, prefix := range []string{"api error:", "error:", "fatal:"} {
		if strings.HasPrefix(strings.ToLower(latest), prefix) {
			latest = strings.TrimSpace(latest[len(prefix):])
			break
		}
	}
	if quotaAlert.MatchString(latest) || quotaExhausted.MatchString(latest) {
		return "error", "usage limit / quota"
	}
	if policyBlock.MatchString(latest) {
		return "blocked", "blocked by policy"
	}
	start := len(tail) - 18
	if start < 0 {
		start = 0
	}
	for _, line := range tail[start:] {
		text := strings.Trim(strings.TrimSpace(line), "│ ║!✕×■⚠")
		lower := strings.ToLower(text)
		if state != "busy" && (strings.HasPrefix(lower, "error:") || strings.HasPrefix(lower, "api error:") || strings.HasPrefix(lower, "fatal:") || strings.HasPrefix(lower, "connection failed")) {
			return "error", "error on screen"
		}
	}
	if tool == "claude" && state == "idle" {
		if composer, ok := screenComposer(tool, tail); ok {
			output := trimBlankTail(tail[:composer.start])
			for len(output) > 0 && claudeCompactNotice.MatchString(output[len(output)-1]) {
				output = trimBlankTail(output[:len(output)-1])
			}
			if len(output) > 0 {
				last := strings.TrimSpace(output[len(output)-1])
				if strings.HasPrefix(last, "✻ ") && claudeDoneLineRe.MatchString(last) && !feedAsk(lines) && !feedOwnerMarker(lines) {
					return "finished", firstNonEmpty(claudeBackgroundWork(lines), "finished")
				}
			}
		}
		// A turn that ended with work still running in the background is not
		// a stop: the session resumes by itself. The state stays "idle" (its
		// callers read it as "the composer can take input"); only the watcher
		// phase marks it. A final message that asks the owner a question or
		// carries the OWNER: marker keeps the normal stop path so it alerts.
		if work := claudeBackgroundWork(lines); work != "" && !feedAsk(lines) && !feedOwnerMarker(lines) {
			return "background", work
		}
	}
	if state == "busy" {
		return "working", ""
	}
	if tool == "codex" && (state == "idle" || state == "prompt") && watchCodexQuestion(lines) {
		return "question", "question to answer"
	}
	if state == "prompt" {
		return "waiting", "needs input"
	}
	if tool == "codex" && state == "idle" && ownerReview.MatchString(watchCodexReply(lines)) {
		return "review", "review / check requested"
	}
	if state == "idle" {
		last := watchLastOutput(tail)
		if completionBanner.MatchString(last) || (tool == "codex" && codexCompletionFooter.MatchString(last)) {
			return "finished", "finished"
		}
		return "idle", "idle / check"
	}
	return "unknown", "state unavailable"
}

// Questions must belong to the latest visible assistant reply, above a live
// composer. A question in a command, past turn or input draft is not a signal.
func watchCodexQuestion(lines []string) bool {
	return ownerQuestion.MatchString(watchCodexReply(lines))
}

var ownerReview = regexp.MustCompile(`(?im)^\s*(?:•\s*)?(?:try\s*:|(?:please\s+)?(?:review|check|verify|test|try)\s+|(?:ready|available)\s+for\s+(?:your\s+)?(?:review|checking|testing)\b)`)

func watchCodexReply(lines []string) string {
	composer, ok := screenComposer("codex", lines)
	if !ok {
		return ""
	}
	tail := lines
	end := composer.start
	start := -1
	for i := 0; i < end; i++ {
		text := strings.TrimSpace(tail[i])
		if strings.HasPrefix(text, "›") {
			start = -1
		}
		if strings.HasPrefix(tail[i], "• ") {
			if strings.HasPrefix(text, "• Ran ") || strings.HasPrefix(text, "• Model changed ") {
				start = -1
				continue
			}
			start = i
		}
	}
	if start < 0 {
		return ""
	}
	return strings.Join(tail[start:end], "\n")
}

func watchLastOutput(lines []string) string {
	end := len(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		text := strings.TrimSpace(lines[i])
		if text == ">" || strings.HasPrefix(text, "❯") || strings.HasPrefix(text, "›") {
			end = i
			if i > 0 && strings.HasPrefix(strings.TrimSpace(lines[i-1]), "───") {
				end = i - 1
			}
			break
		}
	}
	for i := end - 1; i >= 0; i-- {
		text := strings.TrimSpace(lines[i])
		if text == "" || strings.HasPrefix(text, "───") || strings.Contains(text, " · done ") || strings.Contains(text, "new task? /clear") {
			continue
		}
		return strings.Trim(text, "●• ")
	}
	return ""
}
