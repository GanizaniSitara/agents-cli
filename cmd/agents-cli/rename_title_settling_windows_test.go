package main

import (
	"testing"
)

// Renames are issued while sessions are still coming up, when harnesses
// rewrite their window captions (startup banners, turn-end rewrites, status
// suffixes). A moved title on the same verified window must queue and retry
// against the live caption, never fail and never land on a replaced window.
func TestRebaseSettlingTitleAllHarnesses(t *testing.T) {
	captions := map[string][2]string{
		"agy":     {"Antigravity CLI · Starting", "Antigravity CLI · Thread Name"},
		"claude":  {"claude", "Owner Session"},
		"copilot": {"GitHub Copilot", "Example - GitHub Copilot"},
		"codex":   {"Codex", "Resume factory thread"},
		"vibe":    {"Vibe", "Example - Task Complete"},
	}
	const started = "2026-12-30T11:02:20.1234567Z"
	for tool, pair := range captions {
		t.Run(tool, func(t *testing.T) {
			review := func() watchNameReview {
				return watchNameReview{Sample: watchSample{
					Session:           Session{Tool: tool, PID: 42, AgentPID: 43, Title: pair[0]},
					NamingAgentStarted: started,
				}}
			}
			live := func() *Session {
				return &Session{Tool: tool, PID: 42, AgentPID: 43, Title: pair[1]}
			}

			// Same window and agent, caption still settling: re-base onto the
			// live caption and accept it on the next attempt.
			r := review()
			if !rebaseSettlingTitle(&r, live(), started) {
				t.Fatal("identity match refused the re-base")
			}
			if r.Sample.Title != pair[1] {
				t.Fatalf("title = %q, want %q", r.Sample.Title, pair[1])
			}
			if !r.acceptsRenameTitle(pair[1]) {
				t.Fatal("re-based review still rejects the live caption")
			}
			if r.acceptsRenameTitle("Unrelated Window") {
				t.Fatal("re-based review accepts an unrelated caption")
			}

			// Identity moved in any field: refuse, leave the review untouched.
			for name, mutate := range map[string]func(*watchNameReview, *Session, *string){
				"agent-pid":  func(r *watchNameReview, s *Session, _ *string) { s.AgentPID = 44 },
				"tool":       func(r *watchNameReview, s *Session, _ *string) { s.Tool = "other" },
				"started":    func(r *watchNameReview, _ *Session, st *string) { *st = "2026-12-30T11:99:00.0000000Z" },
				"no-started": func(r *watchNameReview, _ *Session, _ *string) { r.Sample.NamingAgentStarted = "" },
			} {
				t.Run(name, func(t *testing.T) {
					r := review()
					s := live()
					st := started
					mutate(&r, s, &st)
					if rebaseSettlingTitle(&r, s, st) {
						t.Fatal("accepted a changed identity")
					}
					if r.Sample.Title != pair[0] {
						t.Fatalf("review title mutated to %q on refusal", r.Sample.Title)
					}
				})
			}
			if rebaseSettlingTitle(&r, nil, started) {
				t.Fatal("accepted a nil live session")
			}
		})
	}
}
