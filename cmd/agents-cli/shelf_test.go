//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestShelfDurableSaveBeforeCloseAndFailure(t *testing.T) {
	for _, closeFails := range []bool{false, true} {
		dir := t.TempDir()
		entry := shelfEntry{ID: "test", Name: "Review", Tool: "codex", Conversation: "verified-id"}
		err := shelfSaveResolved(dir, entry, func(got shelfEntry) error {
			entries, err := shelfRead(dir)
			if err != nil || len(entries) != 1 || entries[0].Conversation != got.Conversation || entries[0].State != "closing" {
				t.Fatal("close ran before durable resume details existed")
			}
			if closeFails {
				return errors.New("native exit refused")
			}
			return nil
		})
		entries, readErr := shelfRead(dir)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if closeFails {
			if err == nil || entries[0].State != "window-open" || entries[0].Problem == "" {
				t.Fatal("lost failed-close recovery")
			}
		} else if err != nil || entries[0].State != "shelved" {
			t.Fatalf("%v %+v", err, entries)
		}
	}
	path := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(path, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	closed := false
	if err := shelfSaveResolved(path, shelfEntry{ID: "fail"}, func(shelfEntry) error { closed = true; return nil }); err == nil || closed {
		t.Fatal("save failure closed the session")
	}
}

func TestShelfConcurrentWritersAndCorruptStore(t *testing.T) {
	dir := t.TempDir()
	var group sync.WaitGroup
	for i := 0; i < 8; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			if err := shelfUpdate(dir, func(entries *[]shelfEntry) error {
				*entries = append(*entries, shelfEntry{ID: shelfID(), Name: "Saved"})
				return nil
			}); err != nil {
				t.Error(err)
			}
		}()
	}
	group.Wait()
	entries, err := shelfRead(dir)
	if err != nil || len(entries) != 8 {
		t.Fatalf("lost shelf entries: %d %v", len(entries), err)
	}
	if err = os.WriteFile(shelfPath(dir), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	called := false
	if err = shelfUpdate(dir, func(*[]shelfEntry) error { called = true; return nil }); err == nil || called {
		t.Fatal("corrupt store was overwritten")
	}
}

func TestShelfDuplicateResumeDoesNotLaunch(t *testing.T) {
	dir := t.TempDir()
	pid := uint32(os.Getpid())
	entry := shelfEntry{ID: "already-open", Tool: "codex", Conversation: "verified", State: "resumed", ResumedPID: pid, ResumedStart: startTime(pid).Format(time.RFC3339Nano), Exe: "must-not-launch.exe"}
	if err := shelfStore(dir, entry); err != nil {
		t.Fatal(err)
	}
	if err := shelfResume(dir, entry.ID); err == nil || !strings.Contains(err.Error(), "already open") {
		t.Fatalf("duplicate resume: %v", err)
	}
	if shelfAlive(pid, "old-start") {
		t.Fatal("reused PID considered same session")
	}
}

func TestShelfTabbedStatus(t *testing.T) {
	const id = "01a2882d-d313-7eb1-b36b-e36b0a0bddbf"
	lines := []string{"Session: " + id, ">_ Session status   v0.177", " Overview   Configuration   Session", "Model: test", "←/→ tabs · esc close", ""}
	if panel := shelfStatusPanel(lines); panel == nil || shelfStatusID(panel) != "" {
		t.Fatal("overview must exclude transcript identity")
	}
	lines[3] = "Session: " + id
	if shelfStatusID(shelfStatusPanel(lines)) != id {
		t.Fatal("missing session-tab identity")
	}
	if shelfStatusPanel(append(lines, "› Ask Codex to do anything")) != nil {
		t.Fatal("historical panel considered open")
	}
}

func TestShelfStatusIdentityAndSearch(t *testing.T) {
	t.Setenv("USERNAME", "test-user")
	if got := watchShortName("Mail | test-user"); got != "Mail" {
		t.Fatal("user suffix leaked into saved short name")
	}
	id := "12345678-1234-5678-1234-123456789abc"
	if got := shelfStatusID([]string{"Historical prose mentions " + id, "│ Session: " + id + " │"}); got != id {
		t.Fatalf("got %q", got)
	}
	if got := shelfStatusID([]string{"Earlier session was " + id}); got != "" {
		t.Fatal("historical prose became identity")
	}
	if got := shelfStatusID([]string{"Session: " + id, "Session: " + id}); got != "" {
		t.Fatal("ambiguous identity accepted")
	}
	rows := watchShelfVisible([]shelfEntry{{Name: "Mail", Tool: "codex", Directory: "C:/project", State: "shelved"}, {Name: "Mail", State: "cancelled"}, {Name: "Search", State: "shelved"}}, "CODEX")
	if len(rows) != 1 || rows[0].Name != "Mail" {
		t.Fatal("Shelf search included wrong sessions")
	}
}

func TestShelfReShelveReplacesSameConversation(t *testing.T) {
	dir := t.TempDir()
	old := shelfEntry{ID: "canonical", Conversation: "same-thread", Tool: "codex", State: "resumed", Source: watchSample{Session: Session{PID: 123}, RootStarted: "old"}}
	if err := shelfStore(dir, old); err != nil {
		t.Fatal(err)
	}
	next := old
	next.State = "closing"
	next.Source.PID = 456
	next.Source.RootStarted = "new"
	if err := shelfStore(dir, next); err != nil {
		t.Fatal(err)
	}
	entries, _ := shelfRead(dir)
	if len(entries) != 1 || entries[0].Source.PID != 456 {
		t.Fatal("re-shelving duplicated conversation")
	}
	if err := shelfStore(dir, next); err == nil {
		t.Fatal("concurrent close claim accepted")
	}
}

func TestShelfInterruptedPendingRecoveryAndIdentityGuard(t *testing.T) {
	dir := t.TempDir()
	e := shelfEntry{ID: "pending", State: "preparing", Source: watchSample{Session: Session{PID: 123, AgentPID: 124}, RootStarted: "original", NamingAgentStarted: "agent"}}
	if err := shelfStore(dir, e); err != nil {
		t.Fatal(err)
	}
	if err := shelfTick(dir); err != nil {
		t.Fatal(err)
	}
	entries, _ := shelfRead(dir)
	if entries[0].State != "pending" {
		t.Fatal("interrupted preparation was not recoverable")
	}
	replacement := e.Source
	replacement.RootStarted = "replacement"
	if shelfSameSource(e.Source, replacement) {
		t.Fatal("PID reuse inherited shelving request")
	}
}

func TestShelfHostExitNeverAppendsToDraft(t *testing.T) {
	if !shelfShellEmpty([]string{`C:\project>`}, `C:\project\`) {
		t.Fatal("empty host prompt not recognized")
	}
	for _, lines := range [][]string{{`C:\project> important-command`}, {`C:\project>`, `a draft`}, {`other prompt`}, nil} {
		if shelfShellEmpty(lines, `C:\project`) {
			t.Fatal("host draft or unknown prompt accepted")
		}
	}
	for _, screen := range []peekResult{
		{
			CursorRow:    2,
			CursorPrefix: `C:\Users\admin>`,
			Lines: []string{
				"  5h limit:            [████░░░░░░░░░░░░░░░░] 21% left (resets 23:56)",
				`C:\Users\admin>        [██████████████░░░░░░] 72% left (resets 07:12 on 21 Dec)`,
				"",
				"  ←/→ tabs · ↑/↓/j/k select · c copy all · u usage settings · esc close",
			},
		},
		{
			CursorRow:    2,
			CursorPrefix: `C:\Users\admin>`,
			Lines: []string{
				"[session ended - window kept alive]─────",
				`C:\Users\admin>Opus 5.5 | ctx 68% left`,
				"⏵⏵ bypass permissions on · 2 shells",
			},
		},
	} {
		if !shelfPromptEmpty(&screen, `C:\Users\admin\`) {
			t.Fatalf("stale TUI debris blocked empty host prompt: %+v", screen)
		}
	}
	for _, screen := range []peekResult{
		{CursorRow: 1, CursorPrefix: `C:\Users\admin>dir`, Lines: []string{`C:\Users\admin>dir`}},
		{CursorRow: 1, CursorPrefix: `C:\Users\admin> `, Lines: []string{`C:\Users\admin>`}},
		{CursorRow: 2, CursorPrefix: "", Lines: []string{`C:\Users\admin>`, ""}},
	} {
		if shelfPromptEmpty(&screen, `C:\Users\admin`) {
			t.Fatalf("accepted non-empty or unready host prompt: %+v", screen)
		}
	}
}

func TestShelfKeepaliveShellAndClaudeSuggestionIdle(t *testing.T) {
	for _, okCmd := range []string{`cmd /k`, `cmd  /k`, `"C:\WINDOWS\System32\cmd.exe" /d /k`, `cmd.exe`} {
		if !shelfKeepaliveCmd(okCmd) {
			t.Fatalf("rejected bare keepalive cmd %q", okCmd)
		}
	}
	for _, badCmd := range []string{`cmd /c build.bat`, `cmd /k server.bat`, `powershell.exe`, ``} {
		if shelfKeepaliveCmd(badCmd) {
			t.Fatalf("accepted command-running shell %q", badCmd)
		}
	}
	suggestion := &peekResult{
		Lines:            []string{"──── old ─", "❯\u00a0suggested follow-up", "────", "auto mode on"},
		ComposerStartRow: 2,
	}
	if !shelfIdle(watchSample{Session: Session{Tool: "claude"}}, suggestion) {
		t.Fatal("Claude follow-up suggestion treated as unsaved draft")
	}
	suggestion.ComposerStartRow = 0
	if shelfIdle(watchSample{Session: Session{Tool: "claude"}}, suggestion) {
		t.Fatal("Claude draft with unknown caret treated as idle")
	}
}

func TestWatchRowMenuParkUnparkNative(t *testing.T) {
	for _, state := range []struct{ parked, pinned bool }{{}, {parked: true}, {pinned: true}} {
		want := []uintptr{watchRowRename, watchRowShelve, watchRowCancelShelve}
		if !state.parked && !state.pinned {
			want = append([]uintptr{watchRowPin}, append(want, watchRowParkDesktop)...)
		}
		menu := watchRowMenu(state.parked, state.pinned)
		defer watchUser.NewProc("DestroyMenu").Call(menu)
		count, _, _ := watchUser.NewProc("GetMenuItemCount").Call(menu)
		if count != uintptr(len(want)) {
			t.Fatalf("state %+v: menu count %d, want %d", state, count, len(want))
		}
		for i, expected := range want {
			id, _, _ := watchUser.NewProc("GetMenuItemID").Call(menu, uintptr(i))
			if id != expected {
				t.Fatalf("state %+v, item %d: got %d, want %d", state, i, id, expected)
			}
		}
	}
}

var (
	ownShelfEnumOnce  sync.Once
	ownShelfEnumCb    uintptr
	ownShelfEnumFound uintptr
)

// findOwnShelfDialog returns this process's AgentsCLIShelf dialog window.
// FindWindowW returns the first top-level match, which can be another
// process's topmost shelf (the running watcher or a concurrent test suite),
// leaving the poller blind to its own dialog; enumerate and filter by class
// and own PID instead.
func findOwnShelfDialog() uintptr {
	ownShelfEnumOnce.Do(func() {
		ownShelfEnumCb = syscall.NewCallback(func(h, lp uintptr) uintptr {
			if watchWindowPID(h) != uint32(os.Getpid()) {
				return 1
			}
			var class [64]uint16
			watchUser.NewProc("GetClassNameW").Call(h, uintptr(unsafe.Pointer(&class[0])), uintptr(len(class)))
			if windows.UTF16ToString(class[:]) == "AgentsCLIShelf" {
				ownShelfEnumFound = h
				return 0
			}
			return 1
		})
	})
	ownShelfEnumFound = 0
	watchUser.NewProc("EnumWindows").Call(ownShelfEnumCb, 0)
	return ownShelfEnumFound
}

func TestShelfNativeSearchAndCloseWithoutFocusChange(t *testing.T) {
	dir := t.TempDir()
	if err := shelfUpdate(dir, func(entries *[]shelfEntry) error {
		for i := 0; i < 25; i++ {
			id := strconv.Itoa(i)
			*entries = append(*entries, shelfEntry{ID: id, Name: "Mail " + id, Tool: "codex", State: "shelved"})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	foreground, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
	focusSamples := startFocusSampler()
	defer focusSamples.stopAndSamples()
	done := make(chan struct{})
	pollerFailed := make(chan string, 1)
	go func() {
		defer close(done)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			h := findOwnShelfDialog()
			if h != 0 && watchDialogItem(h, 3) != 0 {
				list := watchDialogItem(h, 11)
				count, _, _ := watchUser.NewProc("SendMessageW").Call(list, 0x18b, 0, 0)
				if count != 25 {
					time.Sleep(10 * time.Millisecond)
					continue
				}
				edit := watchDialogItem(h, 10)
				var client watchRect
				watchUser.NewProc("GetClientRect").Call(list, uintptr(unsafe.Pointer(&client)))
				item, _, _ := watchUser.NewProc("SendMessageW").Call(list, 0x1a1, 0, 0)
				if item == 0 || int(client.Bottom)/int(item) != 20 {
					t.Errorf("list height %d for row height %d, want 20 rows", client.Bottom, item)
				}
				watchUser.NewProc("SendMessageW").Call(list, 0x197, 5, 0) // LB_SETTOPINDEX
				if top, _, _ := watchUser.NewProc("SendMessageW").Call(list, 0x18e, 0, 0); top != 5 {
					t.Errorf("could not scroll to final row: top index %d", top)
				}
				watchUser.NewProc("SetWindowTextW").Call(edit, uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("missing"))))
				watchUser.NewProc("SendMessageW").Call(h, 0x111, 10|(0x300<<16), edit)
				count, _, _ = watchUser.NewProc("SendMessageW").Call(list, 0x18b, 0, 0)
				if count != 0 {
					t.Error("native search did not filter")
				}
				watchUser.NewProc("PostMessageW").Call(h, 0x111, 2, 0)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		// Never leave the dialog pumping: a poller that cannot find its own
		// window must still close it and report, not hang the suite until the
		// go test timeout. The main goroutine reports the failure so a test
		// that already ended cannot panic on a late log call.
		if h := findOwnShelfDialog(); h != 0 {
			watchUser.NewProc("PostMessageW").Call(h, 0x111, 2, 0)
		}
		pollerFailed <- "shelf dialog did not appear within 3s"
	}()
	if err := watchShelfDialog(dir, false); err != nil {
		t.Fatal(err)
	}
	<-done
	select {
	case msg := <-pollerFailed:
		t.Error(msg)
	default:
	}
	after, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
	checkFocusUnstolen(t, focusSamples, foreground, after)
}

func TestShelfRemoveOnlySelectedEntry(t *testing.T) {
	dir := t.TempDir()
	err := shelfUpdate(dir, func(entries *[]shelfEntry) error {
		*entries = []shelfEntry{{ID: "saved", State: "window-open"}, {ID: "busy", State: "preparing"}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := cmdShelf([]string{"remove", "busy", "--state-dir", dir}); err == nil {
		t.Fatal("removed entry during shelving")
	}
	if err := cmdShelf([]string{"clear", "saved", "--state-dir", dir}); err != nil {
		t.Fatal(err)
	}
	entries, err := shelfRead(dir)
	if err != nil || len(entries) != 1 || entries[0].ID != "busy" {
		t.Fatalf("remaining entries %v, error %v", entries, err)
	}
}

func TestShelfSendAcceptsOnlyShelfCommands(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	for _, args := range [][]string{{"1", "hello"}, {"1", "/rename x"}, {"1"}, {"1", "/exit", "extra"}} {
		if err := cmdShelfSend(args); err == nil || !strings.HasPrefix(err.Error(), "usage:") {
			t.Fatalf("%q accepted: %v", args, err)
		}
	}
}
func TestShelfManualResumeAndHistory(t *testing.T) {
	pid := uint32(os.Getpid())
	live := map[shelfLiveKey]shelfLiveProcess{shelfIdentity("codex", "B", "thread"): {pid, startTime(pid).Format(time.RFC3339Nano)}}
	entries := []shelfEntry{
		{Tool: "codex", Conversation: "thread", State: "shelved", Env: []string{"CODEX_HOME=B"}},
		{Tool: "codex", Conversation: "thread", State: "shelved", Env: []string{"CODEX_HOME=A"}},
		{State: "window-open"}, {State: "cancelled"}, {State: "pending"},
	}
	if !reconcileShelved(entries, live) || entries[0].ResumedPID != pid || entries[0].State != "resumed" || reconcileShelved(entries, live) {
		t.Fatalf("manual resume was not recorded exactly once: %+v", entries[0])
	}
	if rows := watchShelfVisible(entries, ""); len(rows) != 1 || rows[0].Env[0] != "CODEX_HOME=A" {
		t.Fatalf("wrong default shelf: %+v", rows)
	}
	if len(shelfRows(entries, "", true)) != len(entries) {
		t.Fatal("history lost a record")
	}
}
func TestShelfInterruptedStartup(t *testing.T) {
	pid := uint32(os.Getpid())
	process := shelfLiveProcess{pid, startTime(pid).Format(time.RFC3339Nano)}
	entry := shelfEntry{State: "starting", Conversation: shelfFixtureID, ResumedPID: pid, ResumedStart: process.started}
	rows := []shelfEntry{entry}
	if reconcileShelfStarts(rows, nil, nil) || rows[0].State != "starting" {
		t.Fatal("process creation alone confirmed startup")
	}
	rows[0].ResumedStart = "old generation"
	if !reconcileShelfStarts(rows, nil, nil) || len(watchShelfVisible(rows, "")) != 1 || rows[0].Conversation != shelfFixtureID {
		t.Fatal("failed startup lost the saved conversation")
	}
	rows[0] = entry
	if !reconcileShelfStarts(rows, nil, map[shelfLiveProcess]bool{process: true}) || rows[0].State != "resumed" {
		t.Fatal("ready session did not complete startup")
	}
}
