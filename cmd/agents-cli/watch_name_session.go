//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/sys/windows"
)

const watchRenameBusy = "Rename queued until the session is idle."

// A draft in the composer is never overwritten; the dialog queues and retries
// until the owner sends or clears it.
const watchRenameDraft = "Rename queued until the prompt is empty."

// The harness is still in first-run startup; the dialog queues and retries
// until its input loop is ready, instead of staging keys that can never be
// verified.
const watchRenameStarting = "Session is still starting. Rename queued until the prompt is ready."

// The window title moved between the review and the apply (startup captions,
// turn-end rewrites, status suffixes). Root process, agent PID/start time and
// tool are verified before this is returned, so the target is the same window
// and only its caption is still settling; queue and retry against the live
// title instead of failing the rename.
const watchRenameTitleSettling = "Session title is still settling. Rename queued until it stabilizes."

// renameQueuedError reports whether a rename failure means "not ready yet":
// the caller queues and retries instead of reporting a failed rename.
func renameQueuedError(err error) bool {
	if err == nil {
		return false
	}
	switch err.Error() {
	case watchRenameBusy, watchRenameDraft, watchRenameStarting, watchRenameTitleSettling:
		return true
	}
	return false
}

// The conversation under review was replaced. watchFinishRename follows a
// /clear into its successor; any other switch still needs a new review.
const watchRenameConversation = "Claude conversation changed. Reopen Rename."

var codexFooterWarnings = regexp.MustCompile(`^\s+⚠\s+\d+\s+warnings?(?:\s+·\s+f2 to view)?$`)

func watchHarnessRenameSupported(tool string) bool {
	switch tool {
	case "agy", "claude", "copilot", "codex", "opencode", "qwen", "vibe":
		return true
	}
	return false
}

func watchRenameState(tool string, lines []string) string {
	if tool == "agy" {
		return agyComposerState(lines, false)
	}
	return guessState(tool, lines)
}

func watchRenameComposerEmpty(tool string, lines []string) bool {
	if watchRenameState(tool, lines) != "idle" {
		return false
	}
	if tool == "claude" {
		composer, ok := screenComposer(tool, lines)
		return ok && strings.HasPrefix(strings.TrimSpace(lines[composer.start]), "───") && composer.draft == ""
	}
	if tool == "agy" || tool == "copilot" {
		draft, ok := copilotComposer(lines)
		return ok && draft == ""
	}
	composer, ok := screenComposer(tool, lines)
	return ok && composer.draft == ""
}

func renameInputReady(tool string, r *peekResult) bool {
	if renameMenu(tool, r.Lines) {
		return false
	}
	if tool == "opencode" {
		composer, ok := screenComposer(tool, r.Lines)
		caret := strings.TrimSpace(r.CursorPrefix)
		return ok && watchRenameComposerEmpty(tool, r.Lines) && r.CursorRow == composer.start+2 && caret == "┃"
	}
	if tool == "qwen" {
		// Qwen's default and YOLO composers use > and * respectively. Other
		// modes (shell/search) are not safe rename targets.
		caret := strings.TrimSpace(r.CursorPrefix)
		return watchRenameComposerEmpty(tool, r.Lines) && (caret == "" || caret == "*" || caret == ">")
	}
	if tool != "claude" {
		// A harness can briefly paint typed text outside its input frame, which
		// then looks empty. The caret still follows the text, so refuse unless
		// it sits on a bare prompt.
		caret := strings.TrimSpace(r.CursorPrefix)
		return watchRenameComposerEmpty(tool, r.Lines) && (caret == "" || caret == "❯" || caret == ">" || caret == "›")
	}
	// At Home a real draft has the same caret as ghost text. Only accept
	// visible text when the entire single-line suggestion is grey.
	if !claudeRenameReady(r) {
		return false
	}
	draft, row, _ := claudeRenameFrame(r.Lines)
	// composerText normalizes placeholders such as Try "..." to empty.
	// A user can also type that literal text, so check the actual row.
	prompt := strings.TrimSpace(r.Lines[row-1])
	if draft == "" && (prompt == "❯" || prompt == ">" || prompt == "›") {
		return true
	}
	return row == r.ComposerStartRow && r.ComposerDim && !strings.Contains(draft, "\n")
}

func watchHarnessRenameConfirmed(tool, name string, lines []string) bool {
	if tool == "vibe" {
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			if strings.HasPrefix(line, "✓ Session renamed to ") {
				return line == "✓ Session renamed to \""+name+"\"."
			}
		}
		return false
	}
	if tool == "codex" {
		tail := trimBlankTail(lines)
		// Current Codex adds a shortcuts/warnings row below the model row.
		// Never search above the live composer for a matching old footer.
		for i := len(tail) - 1; i >= 0 && i >= len(tail)-3; i-- {
			row := strings.TrimSpace(tail[i])
			if strings.HasPrefix(row, "›") {
				break
			}
			if !strings.HasPrefix(strings.ToLower(row), "gpt-") {
				continue
			}
			for field, rest, ok := strings.Cut(row, " · "); ok; field, rest, ok = strings.Cut(rest, " · ") {
				if contextRemaining.FindString(field) != field || field == "" {
					continue
				}
				suffix, match := strings.CutPrefix(strings.TrimSpace(rest), name)
				return match && (suffix == "" || codexFooterWarnings.MatchString(suffix))
			}
			return false
		}
		return false
	}
	if tool == "claude" && claudeBorderSessionName(lines) == name {
		return true
	}
	// The live composer is not transcript: Copilot and Claude empty prompts can
	// show a placeholder behind the prompt marker that would read as a new command.
	if tool == "claude" {
		if composer, ok := screenComposer("claude", lines); ok && strings.HasPrefix(strings.TrimSpace(lines[composer.start]), "───") {
			lines = lines[:composer.start]
		}
	} else if tool == "qwen" {
		if composer, ok := screenComposer("qwen", lines); ok {
			lines = lines[:composer.start]
		}
	} else if composer, ok := screenComposer("copilot", lines); ok {
		lines = lines[:composer.start]
	}
	lines = withoutQwenCursorMarker(tool, lines)
	command := ""
	confirmed := false
	for _, line := range lines {
		text := strings.TrimSpace(line)
		markers := []string{">", "❯", "›"}
		if tool == "qwen" {
			markers = append(markers, "*")
		}
		for _, marker := range markers {
			if strings.HasPrefix(text, marker) && strings.TrimSpace(strings.TrimPrefix(text, marker)) != "" {
				command = strings.TrimSpace(strings.TrimPrefix(text, marker))
				confirmed = false
			}
		}
		if command != "/rename" && command != "/rename "+name {
			continue
		}
		line = strings.TrimFunc(line, func(r rune) bool {
			return unicode.IsSpace(r) || r == '\uFE0E' || r == '\uFE0F' || strings.ContainsRune("│║●•⎿✓✔", r)
		})
		for _, prefix := range []string{"conversation renamed to", "session renamed to", "session renamed", "session is named", "renamed session to"} {
			if !strings.HasPrefix(strings.ToLower(line), prefix) {
				continue
			}
			value := strings.TrimSpace(line[len(prefix):])
			value = strings.TrimSpace(strings.TrimPrefix(value, ":"))
			if strings.Trim(value, `"`) == name {
				confirmed = true
			}
		}
	}
	return confirmed
}

// Confirmation is distinct from send submission. An echoed command or cleared
// composer never proves the harness saved the session name.
func watchRenameHarness(tool, name string, validate func() error, read func() (*peekResult, error), send func(string) (bool, error), pause func() error) (string, error) {
	if !watchHarnessRenameSupported(tool) || !watchValidName(name) {
		return "", errors.New("Session rename is unavailable or name is invalid.")
	}
	if err := validate(); err != nil {
		return "", err
	}
	before, err := read()
	if err != nil {
		return "", err
	}
	if tool == "codex" && codexStartingScreen(before.Lines) {
		return "", errors.New(watchRenameStarting)
	}
	if !renameInputReady(tool, before) {
		if watchRenameState(tool, before.Lines) == "busy" {
			return "", errors.New(watchRenameBusy)
		}
		return "", errors.New(watchRenameDraft)
	}
	if err := validate(); err != nil {
		return "", err
	}
	submitted, err := send("/rename " + name)
	if err != nil {
		return "", err
	}
	for {
		if err := pause(); err != nil {
			if !submitted {
				return "", errRenameUncertain
			}
			return "", errRenameUnconfirmed
		}
		if err := validate(); err != nil {
			return "", err
		}
		after, err := read()
		if err != nil {
			return "", err
		}
		if after.Title == name && before.Title != name {
			return name, nil
		}
		if before.Title != after.Title && ((tool == "copilot" && after.Title == name+" - GitHub Copilot") ||
			(tool == "agy" && after.Title == "Antigravity CLI · "+name)) {
			return after.Title, nil
		}
		if watchHarnessRenameConfirmed(tool, name, after.Lines) && (submitted || !watchHarnessRenameConfirmed(tool, name, before.Lines)) {
			if !watchRenameTitleExpected(tool, before.Title, after.Title, name) {
				return "", &renameNativeConfirmedError{err: errors.New("Session renamed, but the window title changed independently. Reopen Rename to review it.")}
			}
			return after.Title, nil
		}
	}
}

var errRenameUnconfirmed = errors.New("Session rename was not confirmed. Inspect the session before retrying; window title was not changed by agents-cli.")
var errRenameUncertain = errors.New("Session rename submission is uncertain. Inspect the session before retrying; nothing was resent.")

// renameNativeConfirmedError marks the narrow case where the harness confirmed
// its own saved rename but the window caption changed independently. The title
// return remains empty on every error so foreign captions never become labels.
type renameNativeConfirmedError struct{ err error }

func (e *renameNativeConfirmedError) Error() string { return e.err.Error() }
func (e *renameNativeConfirmedError) Unwrap() error { return e.err }

// Codex shortens its own Windows title separately from the footer. A clipped
// prefix is an expected title transition, never proof of the saved name.
func watchRenameTitleExpected(tool, before, after, name string) bool {
	if before == after || after == name {
		return true
	}
	if tool == "qwen" && strings.TrimSpace(after) == name {
		return true
	}
	if tool == "agy" && after == "Antigravity CLI · "+name {
		return true
	}
	if tool == "claude" && watchComparableTitle(after) == name {
		return true
	}
	if tool == "vibe" && watchRenameTitleEquivalent(tool, after, name) {
		return true
	}
	if tool == "codex" {
		for _, end := range []string{"...", "…"} {
			if prefix, ok := strings.CutSuffix(after, end); ok && prefix != "" && strings.HasPrefix(name, prefix) {
				return true
			}
		}
	}
	return false
}

// The current TUI prints /status and its native identity panel into history.
// Compare the history through the command so a changing footer cannot refresh
// a stale panel. The thread's latest index entry preserves even wrapped names.
func watchCodexStatus(lines []string) (history, id string) {
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "/status" {
			continue
		}
		for j := i + 1; j < len(lines); j++ {
			row := strings.TrimSpace(lines[j])
			if row == "" {
				continue
			}
			if strings.HasPrefix(row, ">_ OpenAI Codex") {
				return strings.Join(lines[:i+1], "\n"), shelfStatusID(lines[j:])
			}
			break
		}
		break
	}
	return "", ""
}

func watchCodexSavedName(home, id, name string) bool {
	if home == "" || id == "" {
		return false
	}
	rows := bytes.Split(subscriptionFileTail(filepath.Join(home, "session_index.jsonl"), 512<<10), []byte{'\n'})
	for i := len(rows) - 1; i >= 0; i-- {
		var entry struct {
			ID   string
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(rows[i], &entry) == nil && entry.ID == id {
			return entry.Name == name
		}
	}
	return false
}

// A named object lives exactly as long as its handles. Both direct CLI
// requests and watcher workers execute this code in separate helpers.
func acquireRename(pid uint32) (windows.Handle, error) {
	h, err := windows.CreateMutex(nil, false, windows.StringToUTF16Ptr(fmt.Sprintf("Local\\agents-cli-rename-%d", pid)))
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		windows.CloseHandle(h)
		return 0, errors.New(watchRenameBusy)
	}
	return h, err
}

func watchApplyReviewedName(review watchNameReview) error {
	if review.Action != "accept" {
		return errors.New("Rename requires explicit confirmation.")
	}
	s := review.Sample
	h, err := acquireRename(s.PID)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if err := applyRename(review); err != nil {
		return err
	}
	if !review.RenameSession && review.Dir != "" {
		return watchSaveName(review.Dir, s, watchNameRecord{Name: review.Name})
	}
	return nil
}

func (review watchNameReview) stillPending() bool {
	if review.PendingEvent == "" {
		return true
	}
	h, err := windows.OpenEvent(windows.SYNCHRONIZE, false, windows.StringToUTF16Ptr(review.PendingEvent))
	if err != nil {
		return false
	}
	windows.CloseHandle(h)
	return true
}

func guardRenameSend(tool string, read func() (*peekResult, error), send func(string) (bool, error)) func(string) (bool, error) {
	return func(text string) (bool, error) {
		fresh, err := read()
		if err != nil {
			return false, err
		}
		if tool == "codex" && codexStartingScreen(fresh.Lines) {
			return false, errors.New(watchRenameStarting)
		}
		if !renameInputReady(tool, fresh) {
			return false, errors.New(watchRenameDraft)
		}
		return send(text)
	}
}

// saveRenameLabelAfterHarness saves every verified success, including an empty
// caption. On error it saves only the narrow native-confirmed marker case.
func saveRenameLabelAfterHarness(review watchNameReview, renameErr error) error {
	if renameErr != nil {
		var confirmed *renameNativeConfirmedError
		if !errors.As(renameErr, &confirmed) {
			return nil
		}
	}
	if review.Dir == "" {
		return nil
	}
	if err := watchSaveName(review.Dir, review.Sample, watchNameRecord{Name: review.Name}); err != nil {
		return fmt.Errorf("Session renamed; saving watcher label failed: %w", err)
	}
	return nil
}

func applyRename(review watchNameReview) (result error) {
	s := review.Sample
	if !review.RenameSession {
		if !review.stillPending() {
			return context.Canceled
		}
		return watchRenameWindow(s, review.Name)
	}
	if !watchHarnessRenameSupported(s.Tool) {
		return errors.New("This harness supports window/tab title rename only.")
	}
	ctx, cancel := context.WithTimeout(operationContext, 20*time.Second)
	defer cancel()
	validate := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if problem := watchTargetProblem(s, watchReadTarget(s)); problem != "" {
			return errors.New(problem)
		}
		if s.NamingAgentStarted == "" || startTime(s.AgentPID).Format(time.RFC3339Nano) != s.NamingAgentStarted {
			return errors.New("Agent process changed. Reopen Rename.")
		}
		if s.Tool == "claude" && review.Conversation != "" {
			_, record, err := claudeSessionRecord(s)
			if err != nil || record.SessionID != review.Conversation {
				return errors.New(watchRenameConversation)
			}
		}
		return nil
	}
	if err := validate(); err != nil {
		return err
	}
	live, procs, err := lookup(strconv.FormatUint(uint64(s.PID), 10))
	if err != nil {
		return err
	}
	if live.AgentPID != s.AgentPID || live.Tool != s.Tool {
		return errors.New("Agent changed. Reopen Rename.")
	}
	if err := requirePolling(live); err != nil {
		return err
	}
	if err := sendable(live); err != nil {
		return err
	}
	if s.Tool != "claude" {
		if err := selfSlashRefusal(live, "inject", "/rename"); err != nil {
			return err
		}
	}
	if s.Tool != "agy" && agentRuntimeWork(*live, procs, commandLine, startTime) > 0 {
		return errors.New(watchRenameBusy)
	}
	if err := attachVerified(s.PID, s.RootStarted, startTime, func() error { return attach(s.PID) }); err != nil {
		return err
	}
	defer pFreeConsole.Call()
	in, err := openConsole("CONIN$")
	if err != nil {
		return err
	}
	defer windows.CloseHandle(in)
	write := func(records []inputRecord) error { return writeInput(in, records) }
	readRows := func(above int) (*peekResult, error) {
		r := peekAttached(above, func(string) bool { return true }, &peekResult{})
		if r.Error != "" {
			return nil, errors.New(r.Error)
		}
		return r, nil
	}
	read := func() (*peekResult, error) { return readRows(0) }
	before, err := read()
	if err != nil {
		return err
	}
	if !review.acceptsRenameTitle(before.Title) {
		// Root process, window owner, agent PID/start time and tool were
		// verified above; also require the console window itself to be the
		// reviewed one, so a replaced window or a switched tab can never
		// inherit the rename. A moved title on the same window means the
		// caption is still settling: queue and retry against the live title
		// (watchFinishRename re-bases the review between attempts).
		h, _, _ := k32.NewProc("GetConsoleWindow").Call()
		if h != review.Sample.HWND && watchConsolePresentation(h) != review.Sample.HWND {
			return errors.New("Title changed. Reopen Rename.")
		}
		return errors.New(watchRenameTitleSettling)
	}
	s.Title = before.Title
	state := watchRenameState(s.Tool, before.Lines)
	if state == "busy" {
		return errors.New(watchRenameBusy)
	}
	if s.Tool == "codex" && codexStartingScreen(before.Lines) {
		return errors.New(watchRenameStarting)
	}
	staged := ""
	defer func() {
		if result == nil || staged == "" {
			return
		}
		cleanErr := cleanupRename(review, staged, validate, read, write)
		if cleanErr == nil {
			return
		}
		result = fmt.Errorf("%w; inspect the composer: %v", result, cleanErr)
		// The staged keys never verifiably reached the composer, so they may
		// still be pending in the console input buffer, where a later Enter
		// would submit them. Drop only events attributable to this staging.
		if n, flushErr := flushStagedInput(in, staged); flushErr == nil && n > 0 {
			result = fmt.Errorf("%w; discarded %d staged input event(s) pending in the console buffer", result, n)
		}
	}()
	send := guardRenameSend(s.Tool, read, func(text string) (submitted bool, err error) {
		audit := startSendAudit("send")
		defer func() { audit.finish(err, false) }()
		audit.input(len(text), true, false, "")
		audit.resolve(live, procs)
		if err = audit.dispatch("inject"); err != nil {
			return false, err
		}
		if err = validate(); err != nil {
			return false, err
		}
		fresh, e := read()
		if e != nil {
			return false, e
		}
		if !renameInputReady(s.Tool, fresh) {
			return false, errors.New(watchRenameDraft)
		}
		if !review.stillPending() {
			return false, context.Canceled
		}
		staged = text
		err = submitRename(review, text, validate, read, write)
		return err == nil, err
	})
	confirmationWait := 8 * time.Second
	if s.Tool == "codex" {
		confirmationWait = 2 * time.Second
	} else if s.Tool == "opencode" {
		confirmationWait = 12 * time.Second
	}
	var deadline time.Time
	pause := func() error {
		if deadline.IsZero() {
			deadline = time.Now().Add(confirmationWait)
		}
		if time.Now().After(deadline) {
			return context.DeadlineExceeded
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
			return nil
		}
	}
	var title string
	if s.Tool == "opencode" {
		audit := startSendAudit("send")
		audit.input(len(review.Name), true, false, "ctrl-r")
		audit.resolve(live, procs)
		if err = audit.dispatch("inject"); err == nil {
			title, err = watchRenameOpenCode(review.Name, validate, read, write, pause)
		}
		if err == nil {
			audit.markSubmitted(true)
		}
		audit.finish(err, false)
	} else {
		title, err = watchRenameHarness(s.Tool, review.Name, validate, read, send, pause)
	}
	if s.Tool == "codex" && (errors.Is(err, errRenameUnconfirmed) || errors.Is(err, errRenameUncertain)) {
		// A narrow footer and a pinned or abbreviated window title can hide
		// the full name. Ask this same idle console for its current thread.
		probe := func() (*peekResult, error) { return readRows(80) }
		screen, e := probe()
		if e != nil {
			return e
		}
		if !watchRenameComposerEmpty(s.Tool, screen.Lines) || !watchRenameTitleExpected(s.Tool, before.Title, screen.Title, review.Name) {
			return err
		}
		prior, _ := watchCodexStatus(screen.Lines)
		if e = validate(); e != nil {
			return e
		}
		if _, e = send("/status"); e != nil {
			return e
		}
		deadline = time.Now().Add(3 * time.Second)
		for pause() == nil {
			if e = validate(); e != nil {
				return e
			}
			screen, e = probe()
			if e != nil {
				return e
			}
			history, id := watchCodexStatus(screen.Lines)
			if history != prior && watchCodexSavedName(live.Home, id, review.Name) && watchRenameTitleExpected(s.Tool, before.Title, screen.Title, review.Name) {
				title, err = screen.Title, nil
				break
			}
		}
	}
	if err == nil {
		staged = "" // Preserve the original success path: label-save failure needs no staged cleanup.
	}
	if saveErr := saveRenameLabelAfterHarness(review, err); saveErr != nil {
		return saveErr
	}
	if err != nil {
		return err
	}
	s.Title = title // The harness itself may already have changed its title.
	if err := watchRenameWindow(s, review.Name); err != nil {
		return fmt.Errorf("Session renamed; window/tab rename failed: %w", err)
	}
	return nil
}

// Current Claude Code displays the active session name inside the top border
// of the framed composer (for example: "────────── INBOX ─"). Require an empty
// composer so an unsubmitted "/rename <name>" draft cannot confirm early.
func claudeBorderSessionName(lines []string) string {
	composer, ok := screenComposer("claude", lines)
	if !ok || composer.draft != "" {
		return ""
	}
	top := strings.TrimSpace(lines[composer.start])
	if !strings.HasPrefix(top, "─") || !strings.HasSuffix(top, "─") || strings.Count(top, "─") < 2 {
		return ""
	}
	return strings.TrimSpace(strings.Trim(top, "─"))
}

// Only the live framed prompt can supply a ghost-text candidate. A real
// draft with the caret at Home will also pass this first check, so the
// sender must verify the entire staged command before pressing Enter.
func claudeRenameFrame(lines []string) (string, int, bool) {
	composer, ok := screenComposer("claude", lines)
	if !ok {
		return "", 0, false
	}
	top := strings.TrimSpace(lines[composer.start])
	if !strings.HasPrefix(top, "───") || !strings.HasSuffix(top, "─") {
		return "", 0, false
	}
	return composer.draft, composer.start + 2, true
}
func claudeRenameReady(r *peekResult) bool {
	draft, row, ok := claudeRenameFrame(r.Lines)
	return ok && claudeState(r.Lines) == "idle" && (draft == "" || row == r.ComposerStartRow)
}

func watchRenameStillBusy(r watchNameReview) bool {
	b, err := os.ReadFile(filepath.Join(r.Dir, "status.json"))
	if err != nil {
		return false
	}
	var receipt watchReceipt
	if json.Unmarshal(b, &receipt) != nil || time.Since(receipt.Updated) > 10*time.Second {
		return false
	}
	for _, e := range receipt.Sessions {
		if watchSameClickSession(e.Sample, r.Sample) {
			if e.Sample.Tool == "agy" {
				return false // Recheck the live composer even while background tasks run.
			}
			return e.Sample.State == "busy" || e.Sample.WorkProcesses > 0
		}
	}
	return false
}
