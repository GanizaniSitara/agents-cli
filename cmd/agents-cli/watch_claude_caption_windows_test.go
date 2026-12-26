package main

import (
	"os"
	"strconv"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Opt-in reproduction on a named disposable Claude console. Require the
// caller to identify both its root PID and the resumed conversation UUID.
func TestClaudeResumedConsoleCaption(t *testing.T) {
	ref := os.Getenv("AGENTS_TEST_CLAUDE_CAPTION_PID")
	if ref == "" {
		t.Skip("requires a disposable resumed Claude session")
	}
	s, _, err := lookup(ref)
	if err != nil || s.Tool != "claude" || strconv.FormatUint(uint64(s.PID), 10) != ref {
		t.Fatalf("disposable PID mismatch: %v", err)
	}
	_, record, err := claudeSessionRecord(watchSample{Session: *s})
	if err != nil || record.SessionID == "" || record.SessionID != os.Getenv("AGENTS_TEST_CLAUDE_CAPTION_UUID") {
		t.Fatalf("disposable conversation mismatch: %v", err)
	}
	r := doPeek(s.PID, 0)
	defer pFreeConsole.Call()
	name := claudeBorderSessionName(r.Lines)
	if r.Error != "" || name != "TECH302-Title-Probe" {
		t.Fatalf("missing disposable session name: %q %s", name, r.Error)
	}
	path := `C:\nvm4w\nodejs\claude.exe`
	ptr := windows.StringToUTF16Ptr(path)
	if ok, _, err := k32.NewProc("SetConsoleTitleW").Call(uintptr(unsafe.Pointer(ptr))); ok == 0 {
		t.Fatal(err)
	}
	r = doPeek(s.PID, 0)
	if r.Title != path || watchRestoreClaudeCaption(r.Title, r.Lines) != name {
		t.Fatalf("caption repair failed: before=%q after=%q", r.Title, watchTerminalConsoleTitle())
	}
}
