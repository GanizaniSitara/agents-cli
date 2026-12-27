package main

import (
	"context"
	"errors"
	"golang.org/x/sys/windows"
	"testing"
	"time"
)

func renameFrame(tool, text string) *peekResult {
	prompt := "❯ "
	if tool == "codex" {
		prompt = "› "
	}
	if tool == "agy" || tool == "vibe" {
		prompt = "> "
	}
	lines := []string{"──────────", prompt + text, "──────────", "? for shortcuts"}
	if tool == "vibe" {
		lines[0] = "──── accept edits ────"
	}
	return &peekResult{Lines: lines, CursorRow: 2, CursorPrefix: lines[1]}
}

func TestRenameBusyReplacement(t *testing.T) {
	for _, tool := range []string{"claude", "codex", "agy", "copilot", "vibe"} {
		for _, before := range []bool{true, false} {
			for _, self := range []bool{true, false} {
				name := tool
				if before {
					name += "/before"
				} else {
					name += "/after"
				}
				if self {
					name += "/self-to-dialog"
				} else {
					name += "/dialog-to-self"
				}
				t.Run(name, func(t *testing.T) {
					var q renameQueue
					s := watchSample{Session: Session{Tool: tool, PID: 42, Title: "Original"}}
					reached, resume := make(chan struct{}), make(chan struct{})
					entered := make(chan string, 3)
					title := s.Title
					barrier := func() { close(reached); <-resume }
					finish := func(ctx context.Context, _ string, r watchNameReview) error {
						if !r.acceptsRenameTitle(title) {
							return errors.New("predecessor rejected")
						}
						if r.Name == "latest" && !before && r.acceptsRenameTitle("Unrelated") {
							return errors.New("unrelated title accepted")
						}
						text := "/rename " + r.Name
						read := func() (*peekResult, error) {
							if r.Name == "old" && before {
								barrier()
							}
							return renameFrame(tool, text), nil
						}
						write := func(records []inputRecord) error {
							if len(records) == 2 && records[0].VK == 0x0d {
								entered <- text
								if r.Name == "old" && !before {
									barrier()
								}
								title = r.Name
							}
							return nil
						}
						return submitRename(r, text, func() error { return nil }, read, write)
					}
					r := watchNameReview{Sample: s, Name: "old", FromSelf: self}
					q.enqueue(context.Background(), "", r, finish)
					select {
					case <-reached:
					case <-time.After(5 * time.Second):
						t.Fatal("did not reach Enter")
					}
					r.Name = "latest"
					r.FromSelf = !self
					q.enqueue(context.Background(), "", r, finish)
					if q.status(s) != "Rename queued: latest" {
						t.Error(q.status(s))
					}
					close(resume)
					deadline := time.Now().Add(5 * time.Second)
					for q.status(s) == "Rename queued: latest" && time.Now().Before(deadline) {
						time.Sleep(time.Millisecond)
					}
					if q.status(s) != "" {
						t.Fatal(q.status(s))
					}
					if !before && (len(entered) == 0 || <-entered != "/rename old") {
						t.Fatal("missing first submission")
					}
					if len(entered) != 1 || <-entered != "/rename latest" {
						t.Fatal("expected exactly the latest submission")
					}
				})
			}
		}
	}
}

func TestRenameInputChecks(t *testing.T) {
	text := "/rename Alpha  Beta"
	for _, tool := range []string{"claude", "codex", "agy", "copilot", "vibe"} {
		r := watchNameReview{Sample: watchSample{Session: Session{Tool: tool}}}
		for _, bad := range []string{text + "Owner", "Owner" + text, "/rename Alpha Beta", "[Pasted Content 30 chars]", text[:10], text} {
			frame := renameFrame(tool, bad)
			if bad == text {
				frame.Lines[3] = "Enter to select"
			}
			for _, cleanup := range []bool{true, false} {
				err := checkedRenameKey(r, text, cleanup, func() (*peekResult, error) { return frame, nil }, func([]inputRecord) error { t.Errorf("%s wrote a key on %q", tool, bad); return nil })
				if err == nil {
					t.Error("expected refusal")
				}
			}
		}
	}
}

func TestRenameVibeCommandMode(t *testing.T) {
	f := renameFrame("vibe", "")
	f.Lines[1] = "/ rename Checksingle"
	f.CursorPrefix = f.Lines[1]
	for _, cleanup := range []bool{false, true} {
		if !exactRenameInput("vibe", f, "/rename Checksingle", cleanup) || exactRenameInput("vibe", f, "/rename Check", cleanup) {
			t.Fatal("command mode mismatch")
		}
	}
}

func TestRenameAGYQuotaPicker(t *testing.T) {
	for _, text := range []string{"", "/rename Example"} {
		f := renameFrame("agy", text)
		f.Lines = append(f.Lines, "Keyboard: ↑/↓ Navigate  enter Select  esc Close", "", "Gemini Carbon · medium")
		if renameInputReady("agy", f) || exactRenameInput("agy", f, "/rename Example", false) {
			t.Fatal("accepted quota picker")
		}
	}
}

func TestRenameSoftWrap(t *testing.T) {
	f := &peekResult{Width: 12, Lines: []string{"────────────", "❯ /rename ab", "  cdef", "────────────", "auto mode on"}, CursorRow: 3, CursorPrefix: "  cdef"}
	for _, cleanup := range []bool{false, true} {
		if !exactRenameInput("claude", f, "/rename abcdef", cleanup) {
			t.Fatal("full width continuation refused")
		}
		if exactRenameInput("claude", f, "/rename abc", cleanup) {
			t.Fatal("accepted prefix")
		}
		f.Width++
		if exactRenameInput("claude", f, "/rename abcdef", cleanup) {
			t.Fatal("accepted hard break")
		}
		f.Width--
	}
}

func TestRenameHelperExclusion(t *testing.T) {
	h, err := acquireRename(987654321)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if _, err := acquireRename(987654321); err == nil || err.Error() != watchRenameBusy {
		t.Fatal(err)
	}
}

func TestRenameCopilotBusyAndTitle(t *testing.T) {
	if watchRenameComposerEmpty("copilot", copilotScreen("", "Working ctrl+c interrupt")) {
		t.Fatal("accepted busy Copilot")
	}
	screen := &peekResult{Title: "GitHub Copilot", Lines: copilotScreen("", "Interactive")}
	title, err := watchRenameHarness("copilot", "Example", func() error { return nil }, func() (*peekResult, error) { return screen, nil }, func(string) (bool, error) {
		screen = &peekResult{Title: "Example - GitHub Copilot"}
		return true, nil
	}, func() error { return nil })
	if err != nil || title != screen.Title {
		t.Fatal(title, err)
	}
}

func TestRenameCleanup(t *testing.T) {
	text := "/rename Test"
	for _, draft := range []string{text, "/rename", "Owner" + text, text + "Owner", text + text, ""} {
		r := &peekResult{Lines: []string{"──── old ─", "❯ " + draft, "────", "auto mode on"}, CursorRow: 2, CursorPrefix: "❯ " + draft}
		if exactRenameInput("claude", r, text, true) != (draft == text) {
			t.Errorf("draft %q", draft)
		}
		r.CursorPrefix = "❯ "
		if exactRenameInput("claude", r, text, true) {
			t.Error("caret moved")
		}
	}
}

func TestRenameFailureRow(t *testing.T) {
	var q renameQueue
	r := watchNameReview{Name: "target"}
	q.enqueue(context.Background(), "", r, func(context.Context, string, watchNameReview) error { return errors.New("failed") })
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if q.status(r.Sample) == "Rename failed: target" {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal(q.status(r.Sample))
}

// Seen live: Copilot painted the draft below its footer, leaving the framed
// input blank while the caret stayed at the end of the draft.
func TestRenameDraftPaintedOutsideFrame(t *testing.T) {
	for _, tool := range []string{"codex", "agy", "copilot", "vibe"} {
		f := renameFrame(tool, "")
		if !renameInputReady(tool, f) {
			t.Fatal(tool, "refused an empty composer")
		}
		f.Lines[3] += "O"
		f.CursorRow, f.CursorPrefix = 5, "wnerDraft"
		send := guardRenameSend(tool, func() (*peekResult, error) { return f, nil }, func(string) (bool, error) {
			t.Error(tool, "typed onto a draft")
			return true, nil
		})
		if _, err := send("/rename Example"); err == nil || err.Error() != watchRenameDraft {
			t.Error(tool, err)
		}
	}
}
