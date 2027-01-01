//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const vibeRenameTestRule = "─────────────────────────────────────────────────────────────────────────────────── Mistral 5 Flash (Preview)[max] · auto approve ─"

func vibeRenameEmptyScreen(title string) *peekResult {
	return &peekResult{
		Title:        title,
		Lines:        []string{vibeRenameTestRule, ">", "", strings.Repeat("─", 131)},
		Width:        131,
		CursorRow:    2,
		CursorPrefix: ">",
	}
}

func TestRenameVibeDamagedBorderRegression(t *testing.T) {
	const input = "/ rename demo project"
	const damaged = " ─          n     /                e   e      E       e                                                ─               ─    ─    ─"
	frame := func(border string) *peekResult {
		return &peekResult{
			Lines:        []string{`✓ Session renamed to "demo project".`, vibeRenameTestRule, input, border, "usage ████▍ 73% · ctx ██▉ 190k/400"},
			Width:        131,
			CursorRow:    3,
			CursorPrefix: input,
		}
	}
	for _, cleanup := range []bool{false, true} {
		if !exactRenameInput("vibe", frame(strings.Repeat("─", 131)), "/rename demo project", cleanup) {
			t.Errorf("clean control border refused (cleanup=%v)", cleanup)
		}
		if !exactRenameInput("vibe", frame(damaged), "/rename demo project", cleanup) {
			t.Errorf("verified damaged composer border refused (cleanup=%v)", cleanup)
		}
	}
	foreign := frame(damaged)
	foreign.Lines = append(foreign.Lines[:3], append([]string{"Owner text"}, foreign.Lines[3:]...)...)
	if exactRenameInput("vibe", foreign, "/rename demo project", false) {
		t.Error("foreign row inside the composer was accepted")
	}
	inexact := frame(damaged)
	inexact.Lines[2] = input + "Owner"
	inexact.CursorPrefix = inexact.Lines[2]
	if exactRenameInput("vibe", inexact, "/rename demo project", false) {
		t.Error("inexact command was accepted with a damaged border")
	}
}

func vibeRenameModeRemnantFrame(column int, cursorAfterRemnant bool) *peekResult {
	const command = "/ rename inbox"
	const remnant = "iew)[ma"
	input := command + strings.Repeat(" ", column-len([]rune(command))) + remnant
	cursor := command
	if cursorAfterRemnant {
		cursor = input
	}
	return &peekResult{
		Lines:        []string{vibeRenameTestRule, input, "", strings.Repeat("─", 131)},
		Width:        131,
		CursorRow:    2,
		CursorPrefix: cursor,
	}
}

func TestRenameVibeVerifiedModeRemnantRegression(t *testing.T) {
	for _, cleanup := range []bool{false, true} {
		if !exactRenameInput("vibe", vibeRenameModeRemnantFrame(105, false), "/rename inbox", cleanup) {
			t.Errorf("mode-rule remnant with matching column and caret refused (cleanup=%v)", cleanup)
		}
	}
	for name, frame := range map[string]*peekResult{
		"wrong cursor":       vibeRenameModeRemnantFrame(105, true),
		"wrong column":       vibeRenameModeRemnantFrame(104, false),
		"unmatched fragment": vibeRenameModeRemnantFrame(56, false),
	} {
		for _, cleanup := range []bool{false, true} {
			if exactRenameInput("vibe", frame, "/rename inbox", cleanup) {
				t.Errorf("%s accepted (cleanup=%v)", name, cleanup)
			}
		}
	}
	foreign := vibeRenameModeRemnantFrame(105, false)
	foreign.Lines[1] += "Owner"
	if exactRenameInput("vibe", foreign, "/rename inbox", false) {
		t.Error("foreign text following a mode-rule fragment was accepted")
	}
}

func TestRenameVibeCaptionSuffixRegression(t *testing.T) {
	for _, title := range []string{"inbox", ">> inbox", "? inbox", "inbox - Task Complete", "? inbox - Action Required", "inbox - Task failed"} {
		if !watchRenameTitleExpected("vibe", "Old", title, "inbox") {
			t.Errorf("confirmation rejected comparable caption %q", title)
		}
		if !watchRenameTitleMatches("vibe", title, "Old", "inbox") {
			t.Errorf("window guard rejected comparable caption %q", title)
		}
	}
	for _, title := range []string{">> Other", "inbox - Unexpected", "Other - Task Complete"} {
		if watchRenameTitleExpected("vibe", "Old", title, "inbox") {
			t.Errorf("confirmation accepted unrelated caption %q", title)
		}
		if watchRenameTitleMatches("vibe", title, "Old", "inbox") {
			t.Errorf("window guard accepted unrelated caption %q", title)
		}
	}
}

func runVibeRenameHarnessForTest(t *testing.T, afterTitle string) (string, error) {
	t.Helper()
	return runVibeRenameHarnessTitlesForTest(t, "Old", afterTitle)
}

func runVibeRenameHarnessTitlesForTest(t *testing.T, beforeTitle, afterTitle string) (string, error) {
	t.Helper()
	before := vibeRenameEmptyScreen(beforeTitle)
	after := vibeRenameEmptyScreen(afterTitle)
	after.Lines = append([]string{`✓ Session renamed to "inbox".`}, after.Lines...)
	after.CursorRow++
	reads := 0
	read := func() (*peekResult, error) {
		reads++
		if reads == 1 {
			return before, nil
		}
		return after, nil
	}
	send := func(text string) (bool, error) {
		if text != "/rename inbox" {
			t.Errorf("sent %q", text)
		}
		return true, nil
	}
	return watchRenameHarness("vibe", "inbox", func() error { return nil }, read, send, func() error { return nil })
}

func TestRenameVibeNativeConfirmationCaptionRegression(t *testing.T) {
	title, err := runVibeRenameHarnessForTest(t, ">> inbox")
	if err != nil || title != ">> inbox" {
		t.Fatalf("native confirmation with running caption: title=%q err=%v", title, err)
	}
}

func TestRenameNativeSuccessThenWindowFailureSavesLabel(t *testing.T) {
	title, err := runVibeRenameHarnessForTest(t, "Independent caption")
	if err == nil || !strings.Contains(err.Error(), "renamed") {
		t.Fatalf("independent caption error = %v", err)
	}
	if title != "" {
		t.Errorf("foreign caption escaped the error contract: %q", title)
	}
	var confirmed *renameNativeConfirmedError
	if !errors.As(err, &confirmed) {
		t.Fatalf("native confirmation was not marked: %T %v", err, err)
	}
	dir := t.TempDir()
	review := watchNameReview{Dir: dir, Name: "inbox", Sample: watchSample{Session: Session{PID: 4242, AgentPID: 4243, Tool: "vibe"}, RootStarted: "root", NamingAgentStarted: "agent"}}
	if saveErr := saveRenameLabelAfterHarness(review, err); saveErr != nil {
		t.Fatal(saveErr)
	}
	record, ok := watchReadNames(dir)[watchNameKey(review.Sample)]
	if !ok || record.Name != "inbox" {
		t.Fatalf("verified native rename did not save its label: %+v, present=%v", record, ok)
	}
}

func TestRenameVerifiedSuccessWithEmptyCaptionSavesLabel(t *testing.T) {
	title, err := runVibeRenameHarnessTitlesForTest(t, "", "")
	if err != nil || title != "" {
		t.Fatalf("empty-caption native success: title=%q err=%v", title, err)
	}
	dir := t.TempDir()
	review := watchNameReview{Dir: dir, Name: "inbox", Sample: watchSample{Session: Session{PID: 4242, Tool: "vibe"}}}
	if saveErr := saveRenameLabelAfterHarness(review, err); saveErr != nil {
		t.Fatal(saveErr)
	}
	record, ok := watchReadNames(dir)[watchNameKey(review.Sample)]
	if !ok || record.Name != "inbox" {
		t.Fatalf("empty-caption success did not save its label: %+v, present=%v", record, ok)
	}
}

func TestRenameUnverifiedFailureDoesNotSaveLabel(t *testing.T) {
	dir := t.TempDir()
	review := watchNameReview{Dir: dir, Name: "inbox", Sample: watchSample{Session: Session{PID: 4242, Tool: "vibe"}}}
	if err := saveRenameLabelAfterHarness(review, errors.New("unverified failure")); err != nil {
		t.Fatal(err)
	}
	if names := watchReadNames(dir); len(names) != 0 {
		t.Fatalf("unverified failure saved a label: %+v", names)
	}
}

func TestRenameTimeoutReturnsDiagnostic(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	review := watchNameReview{Dir: t.TempDir(), Name: "inbox", Sample: watchSample{Session: Session{PID: 4242, Tool: "vibe"}}}
	err := watchFinishRename(ctx, "", review)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("timeout error = %v", err)
	}
	for _, want := range []string{"4242", "inbox", "no attempt completed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("timeout error %q lacks %q", err, want)
		}
	}
}

func TestRenameQueueLogsTimeoutReason(t *testing.T) {
	dir := t.TempDir()
	parent, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	review := watchNameReview{Dir: dir, Name: "inbox", Sample: watchSample{Session: Session{PID: 4242, Tool: "vibe"}}}
	var queue renameQueue
	queue.enqueue(parent, "", review, func(ctx context.Context, _ string, _ watchNameReview) error {
		<-ctx.Done()
		return fmt.Errorf("%w; last_retry=%q", ctx.Err(), watchRenameDraft)
	})
	deadline := time.Now().Add(2 * time.Second)
	for queue.status(review.Sample) != "Rename failed: inbox" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := queue.status(review.Sample); got != "Rename failed: inbox" {
		t.Fatalf("queue status = %q", got)
	}
	data, err := os.ReadFile(filepath.Join(dir, "watcher.log"))
	if err != nil {
		t.Fatalf("timeout diagnostic was not logged: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var event struct {
			Event string `json:"event"`
			Stage string `json:"stage"`
		}
		if json.Unmarshal([]byte(line), &event) == nil && event.Event == "name-apply-timeout" &&
			strings.Contains(event.Stage, "4242") && strings.Contains(event.Stage, "inbox") && strings.Contains(event.Stage, watchRenameDraft) {
			return
		}
	}
	t.Fatalf("timeout log lacks target, name, or last reason: %s", data)
}

func TestRenameQueueDoesNotLogAttemptDeadlineAsQueueTimeout(t *testing.T) {
	dir := t.TempDir()
	review := watchNameReview{Dir: dir, Name: "inbox", Sample: watchSample{Session: Session{PID: 4242, Tool: "vibe"}}}
	var queue renameQueue
	queue.enqueue(context.Background(), "", review, func(context.Context, string, watchNameReview) error {
		return fmt.Errorf("helper attempt: %w", context.DeadlineExceeded)
	})
	deadline := time.Now().Add(2 * time.Second)
	for queue.status(review.Sample) != "Rename failed: inbox" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := queue.status(review.Sample); got != "Rename failed: inbox" {
		t.Fatalf("queue status = %q", got)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "watcher.log")); err == nil {
		t.Fatalf("attempt deadline mislogged as queue timeout: %s", data)
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

const vibeRenameTestSessionID = "00000000-0000-4000-8000-000000000001"

func writeVibeRenameMetadata(t *testing.T, title, source string) {
	t.Helper()
	profile := t.TempDir()
	t.Setenv("VIBE_HOME", profile)
	unified := filepath.Join(profile, "logs", "session", "unified", vibeRenameTestSessionID)
	if err := os.MkdirAll(unified, 0700); err != nil {
		t.Fatal(err)
	}
	meta := map[string]any{
		"session_id":        vibeRenameTestSessionID,
		"parent_session_id": nil,
		"origin_directory":  `C:\`,
		"title":             title,
		"title_source":      source,
	}
	data, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(unified, "meta.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(profile, "logs", "session", "active")
	if err := os.MkdirAll(active, 0700); err != nil {
		t.Fatal(err)
	}
	lease, _ := json.Marshal(map[string]any{
		"acquired_at": "2027-01-01T00:00:00Z",
		"process_id":  os.Getpid(),
		"session_id":  vibeRenameTestSessionID,
	})
	if err := os.WriteFile(filepath.Join(active, vibeRenameTestSessionID+".lock.json"), lease, 0600); err != nil {
		t.Fatal(err)
	}
}

func vibeRenameLaunchSession() Session {
	pid := uint32(os.Getpid())
	return Session{PID: pid, AgentPID: pid, Tool: "vibe", Name: "PROJ-17", Task: "PROJ-17-example", Title: "Vibe PROJ-17", Alive: true}
}

func TestVibeManualTitlePanelAndLSFastLiveAgreement(t *testing.T) {
	writeVibeRenameMetadata(t, "demo project", "manual")
	fast := vibeRenameLaunchSession()
	refreshScreen(&fast, false, func(uint32, int) (*peekResult, error) {
		t.Fatal("fast discovery read a console")
		return nil, nil
	})
	live := vibeRenameLaunchSession()
	refreshScreen(&live, true, func(uint32, int) (*peekResult, error) {
		return vibeRenameEmptyScreen(">> demo project"), nil
	})
	panel := watchSample{Session: vibeRenameLaunchSession(), RootStarted: "root", NamingAgentStarted: "agent"}
	panel.Title = "demo project"
	names := map[string]watchNameRecord{watchNameKey(panel): {Name: "P5"}}
	watchApplyNameRecord(&panel, names, true)
	for surface, got := range map[string]Session{"ls --fast": fast, "live ls": live, "panel": panel.Session} {
		if got.Name != "demo project" {
			t.Errorf("%s name = %q, want manual native title", surface, got.Name)
		}
		if got.Task != "PROJ-17-example" {
			t.Errorf("%s lost task slug: %q", surface, got.Task)
		}
	}
}

func TestVibeManualTitlePreservesAdoptedAutoAndConflictLabels(t *testing.T) {
	t.Run("adopted", func(t *testing.T) {
		writeVibeRenameMetadata(t, "demo project", "manual")
		s := vibeRenameLaunchSession()
		s.Name, s.ReadOnly = "Owner adopted label", true
		refreshScreen(&s, false, func(uint32, int) (*peekResult, error) { return nil, nil })
		if s.Name != "Owner adopted label" {
			t.Fatalf("adopted label replaced by %q", s.Name)
		}
	})
	t.Run("automatic", func(t *testing.T) {
		writeVibeRenameMetadata(t, "Automatic caption", "auto")
		s := vibeRenameLaunchSession()
		refreshScreen(&s, false, func(uint32, int) (*peekResult, error) { return nil, nil })
		if s.Name != "PROJ-17" {
			t.Fatalf("automatic title replaced launch label with %q", s.Name)
		}
	})
	t.Run("live conflict", func(t *testing.T) {
		writeVibeRenameMetadata(t, "demo project", "manual")
		s := vibeRenameLaunchSession()
		refreshScreen(&s, true, func(uint32, int) (*peekResult, error) {
			return vibeRenameEmptyScreen("Different live caption"), nil
		})
		if s.Name != "PROJ-17" {
			t.Fatalf("conflicting live caption adopted metadata title %q", s.Name)
		}
	})
	t.Run("live matching saved name", func(t *testing.T) {
		writeVibeRenameMetadata(t, "demo project", "manual")
		s := watchSample{Session: vibeRenameLaunchSession(), RootStarted: "root", NamingAgentStarted: "agent"}
		s.Title = "saved label"
		names := map[string]watchNameRecord{watchNameKey(s): {Name: "saved label"}}
		watchApplyNameRecord(&s, names, true)
		if s.Name != "saved label" {
			t.Fatalf("live-matching saved label lost to conflicting metadata: %q", s.Name)
		}
	})
}

func TestVibeManualTitlePreservesTicketReference(t *testing.T) {
	writeVibeRenameMetadata(t, "PROJ-18 fix rename", "manual")
	s := vibeRenameLaunchSession()
	refreshScreen(&s, false, func(uint32, int) (*peekResult, error) { return nil, nil })
	if s.Name != "PROJ-18" || s.FullName != "PROJ-18 fix rename" || s.Task != "PROJ-17-example" {
		t.Fatalf("ticket/title/task not preserved: %+v", s)
	}
}
