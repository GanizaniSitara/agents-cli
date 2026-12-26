//go:build windows

package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestEnterDelay(t *testing.T) {
	cases := []struct {
		length int
		want   time.Duration
	}{
		{0, 150 * time.Millisecond},
		{-10, 150 * time.Millisecond},
		{50, 500 * time.Millisecond},
		{100, 500 * time.Millisecond},
		{200, 600 * time.Millisecond},
		{1500, 1200 * time.Millisecond},
		{2000, 1500 * time.Millisecond},
		{3000, 2000 * time.Millisecond},
	}
	for _, c := range cases {
		if got := enterDelay(c.length); got != c.want {
			t.Errorf("enterDelay(%d) = %v, want %v", c.length, got, c.want)
		}
	}
}

func TestIsSubmitted(t *testing.T) {
	// Codex: unsubmitted paste box
	codexPasted := []string{
		"› [Pasted Content 1500 chars]",
		"  Ctrl+x Ctrl+s to submit",
	}
	if isSubmitted("codex", "func longCode() {}", codexPasted) {
		t.Error("unsubmitted paste box must not report submitted")
	}

	// Codex: working turn
	codexWorking := []string{
		"Working (4m 43s • esc to interrupt)",
		"",
		"› Ask Codex to do anything",
	}
	if !isSubmitted("codex", "func longCode() {}", codexWorking) {
		t.Error("working turn must report submitted")
	}

	// Codex: composer cleared after submission
	codexCleared := []string{
		"Previous output line 1",
		"Previous output line 2",
		"› Ask Codex to do anything",
	}
	if !isSubmitted("codex", "hello world", codexCleared) {
		t.Error("cleared composer must report submitted")
	}

	// Codex: unsubmitted prompt text matching placeholder prefix
	codexUnsubmittedText := []string{
		"Previous output line 1",
		"› Ask Codex to refactor this function immediately",
	}
	if isSubmitted("codex", "Ask Codex to refactor this function immediately", codexUnsubmittedText) {
		t.Error("unsubmitted text in composer must not report submitted")
	}

	// Claude: busy state
	claudeBusy := []string{
		"✢ Misting… (10s · ↓ 550 tokens)",
		"",
		"> We should probably run it every day to be honest.",
		"❯",
	}
	if !isSubmitted("claude", "run it every day", claudeBusy) {
		t.Error("claude busy must report submitted")
	}

	// Claude: unsubmitted composer
	claudeUnsubmitted := []string{
		"> run it every day",
		"  ctrl+x ctrl+s to send now",
	}
	if isSubmitted("claude", "run it every day", claudeUnsubmitted) {
		t.Error("claude unsubmitted must not report submitted")
	}

	// Vibe: busy state
	vibeBusy := []string{
		"⠉⠁ Generating… (0s Esc/Ctrl+C to interrupt)",
	}
	if !isSubmitted("vibe", "echo hi", vibeBusy) {
		t.Error("vibe generating must report submitted")
	}

	// Approval prompt dialog
	promptScreen := []string{
		"Do you trust the contents of this project?",
		"> Yes, I trust this folder",
		"  No, exit",
	}
	if !isSubmitted("agy", "trust project", promptScreen) {
		t.Error("approval prompt must report submitted")
	}

	// cmd.exe: unsubmitted
	cmdUnsubmitted := []string{
		`C:\git\agents-cli> echo AGENTS_TRANSPORT_OK`,
	}
	if isSubmitted("other", "echo AGENTS_TRANSPORT_OK", cmdUnsubmitted) {
		t.Error("cmd unsubmitted line must not report submitted")
	}

	// cmd.exe: submitted with cleared prompt
	cmdSubmitted := []string{
		"AGENTS_TRANSPORT_OK",
		`C:\git\agents-cli>`,
	}
	if !isSubmitted("other", "echo AGENTS_TRANSPORT_OK", cmdSubmitted) {
		t.Error("cmd cleared prompt must report submitted")
	}
}

func TestSubmissionVerifier(t *testing.T) {
	// Case 1: First try succeeds immediately
	keyCalls := 0
	peekCalls := 0
	now := time.Now()
	v1 := submissionVerifier{
		peek: func(pid uint32, above int) (*peekResult, error) {
			peekCalls++
			return &peekResult{Lines: []string{"Working (1s • esc to interrupt)", "›"}}, nil
		},
		key: func(pid uint32, tool, key string) error {
			keyCalls++
			return nil
		},
		alive: func(pid uint32) bool { return true },
		sleep: func(d time.Duration) { now = now.Add(d) },
		now:   func() time.Time { return now },
	}
	s := &Session{PID: 100, Tool: "codex", Alive: true}
	if !v1.verify(s, "some text") {
		t.Error("verify should return true on first try")
	}
	if keyCalls != 0 {
		t.Errorf("keyCalls = %d, want 0", keyCalls)
	}

	// Case 2: Swallowed on first try, retry succeeds
	keyCalls = 0
	peekCalls = 0
	now = time.Now()
	v2 := submissionVerifier{
		peek: func(pid uint32, above int) (*peekResult, error) {
			peekCalls++
			if keyCalls == 0 {
				return &peekResult{Lines: []string{"› [Pasted Content 1500 chars]"}}, nil
			}
			return &peekResult{Lines: []string{"Working (0s • esc to interrupt)", "›"}}, nil
		},
		key: func(pid uint32, tool, key string) error {
			keyCalls++
			return nil
		},
		alive: func(pid uint32) bool { return true },
		sleep: func(d time.Duration) { now = now.Add(d) },
		now:   func() time.Time { return now },
	}
	if !v2.verify(s, "some text") {
		t.Error("verify should return true after retry")
	}
	if keyCalls != 1 {
		t.Errorf("keyCalls = %d, want 1", keyCalls)
	}

	// Case 3: Complete failure even after retry
	keyCalls = 0
	peekCalls = 0
	now = time.Now()
	v3 := submissionVerifier{
		peek: func(pid uint32, above int) (*peekResult, error) {
			peekCalls++
			return &peekResult{Lines: []string{"› [Pasted Content 1500 chars]"}}, nil
		},
		key: func(pid uint32, tool, key string) error {
			keyCalls++
			return nil
		},
		alive: func(pid uint32) bool { return true },
		sleep: func(d time.Duration) { now = now.Add(d) },
		now:   func() time.Time { return now },
	}
	if v3.verify(s, "some text") {
		t.Error("verify should return false on persistent failure")
	}
	if keyCalls != 1 {
		t.Errorf("keyCalls = %d, want 1", keyCalls)
	}

	// Case 4: Explicit send verifies muted sessions without changing mute.
	peekCalls = 0
	keyCalls = 0
	sMuted := &Session{PID: 101, Tool: "codex", Alive: true, PollingMuted: true}
	if v3.verify(sMuted, "some text") {
		t.Error("muted draft must not be reported as submitted")
	}
	if peekCalls == 0 || keyCalls != 1 || !sMuted.PollingMuted {
		t.Errorf("peekCalls=%d keyCalls=%d muted=%v", peekCalls, keyCalls, sMuted.PollingMuted)
	}

	// Case 5: Target exits during command (e.g. exit)
	peekCalls = 0
	vExit := submissionVerifier{
		peek: func(pid uint32, above int) (*peekResult, error) {
			return nil, errors.New("attach failed: process exited")
		},
		key: func(pid uint32, tool, key string) error {
			return nil
		},
		alive: func(pid uint32) bool { return false },
		sleep: func(d time.Duration) { now = now.Add(d) },
		now:   func() time.Time { return now },
	}
	if vExit.verify(s, "exit") {
		t.Error("Codex exit without observing an empty composer cannot confirm submission")
	}
}

func TestBusyCodexRequiresClearComposer(t *testing.T) {
	for _, tc := range []struct {
		lines []string
		want  bool
	}{
		{[]string{"Working (1s • esc to interrupt)"}, false},
		{[]string{"Working (1s • esc to interrupt)", "› first line", "  continued", "tab to queue message"}, false},
		{[]string{"Working (1s • esc to interrupt)", "›", "tab to queue message"}, true},
	} {
		cursor := 2
		if tc.want {
			cursor = 1
		}
		if got := isSubmitted("codex", "first line continued", tc.lines, cursor); got != tc.want {
			t.Errorf("screen %q: submitted=%v, want %v", tc.lines, got, tc.want)
		}
	}
}

func TestCodexWaitsForDraftBeforeEnter(t *testing.T) {
	now := time.Now()
	reads, enters := 0, 0
	v := submissionVerifier{
		now:   func() time.Time { return now },
		sleep: func(d time.Duration) { now = now.Add(d) },
		peek: func(uint32, int) (*peekResult, error) {
			reads++
			draft := "›"
			switch reads {
			case 2:
				draft = "› fir"
			case 3:
				draft = "› first line"
			}
			return &peekResult{Lines: []string{"Working (1s • esc to interrupt)", draft}}, nil
		},
		key: func(uint32, string, string) error {
			enters++
			if reads != 3 {
				t.Fatalf("Enter after %d reads, before observing the full draft", reads)
			}
			return nil
		},
	}
	if !v.submitCodexDraft(&Session{Tool: "codex"}, "first line") || enters != 1 || reads != 4 {
		t.Errorf("expected one Enter and a verified clear, got enters=%d reads=%d", enters, reads)
	}
}

// Screens recorded from Codex 0.177.4 on 26 Dec 2026.
func TestCodexDraftMatchesRecordedScreens(t *testing.T) {
	footer := []string{"", "  GPT-6.2-Sol low · C:\\src · Wait 70 seconds", "  tab to queue message"}
	for _, tc := range []struct {
		name, text string
		draft      []string
		want       bool
	}{
		{"path wrapped mid-word", "look at C:/src/longdirectory/anotherlongfile.go and report", []string{"› look at C:/src/longdirectory/", "  anotherlongfile.go and report"}, true},
		{"line feeds dropped", "first line\n\nsecond  para\n- bullet", []string{"› first linesecond  para- bullet"}, true},
		{"paste pill", strings.Repeat("x", 1446), []string{"› [Pasted Content 1446 chars]"}, true},
		{"partial paint", "Reply ACK2.", []string{"› R"}, false},
		{"not painted yet", "Reply ACK2.", []string{"› Ask Codex to do anything"}, false},
	} {
		lines := append([]string{"Working (49s • esc to interrupt)", ""}, append(tc.draft, footer...)...)
		if got := codexDraftMatches(tc.text, lines); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCodexWaitsForPastePillToSettle(t *testing.T) {
	now := time.Now()
	reads, enters := 0, 0
	drafts := []string{"› Ask Codex to do anything", "› [Pasted Content 1154 chars]e", "› [Pasted Content 1446 chars]", "› [Pasted Content 1446 chars]", "›"}
	v := submissionVerifier{
		now:   func() time.Time { return now },
		sleep: func(d time.Duration) { now = now.Add(d) },
		peek: func(uint32, int) (*peekResult, error) {
			draft := drafts[min(reads, len(drafts)-1)]
			reads++
			return &peekResult{Lines: []string{"Working (1s • esc to interrupt)", draft}}, nil
		},
		key: func(uint32, string, string) error {
			enters++
			if reads != 4 {
				t.Errorf("Enter after %d reads, before the paste settled", reads)
			}
			return nil
		},
	}
	if !v.submitCodexDraft(&Session{Tool: "codex"}, strings.Repeat("x", 1446)) || enters != 1 {
		t.Errorf("expected one Enter and a verified clear, got enters=%d", enters)
	}
}

func TestCodexNeverPaintedDraftIsNotSubmitted(t *testing.T) {
	now := time.Now()
	v := submissionVerifier{
		now:   func() time.Time { return now },
		sleep: func(d time.Duration) { now = now.Add(d) },
		peek: func(uint32, int) (*peekResult, error) {
			return &peekResult{Lines: []string{"Working (1s • esc to interrupt)", "›"}}, nil
		},
		key: func(uint32, string, string) error { t.Error("Enter without an observed draft"); return nil },
	}
	if v.submitCodexDraft(&Session{Tool: "codex"}, "first line") {
		t.Error("an empty composer that never showed the draft cannot confirm submission")
	}
}

func TestCodexSlowClearIsVerifiedWithoutSecondEnter(t *testing.T) {
	start := time.Now()
	now, entered := start, time.Time{}
	enters := 0
	const lag = 2500 * time.Millisecond
	v := submissionVerifier{
		now:   func() time.Time { return now },
		sleep: func(d time.Duration) { now = now.Add(d) },
		peek: func(uint32, int) (*peekResult, error) {
			draft := "›"
			if now.Sub(start) >= lag && (entered.IsZero() || now.Sub(entered) < lag) {
				draft = "› first line"
			}
			return &peekResult{Lines: []string{"Working (1s • esc to interrupt)", draft}}, nil
		},
		key: func(uint32, string, string) error { entered = now; enters++; return nil },
	}
	if !v.submitCodexDraft(&Session{Tool: "codex"}, "first line") || enters != 1 {
		t.Errorf("slow clear: want verified with one Enter, got enters=%d", enters)
	}
}
