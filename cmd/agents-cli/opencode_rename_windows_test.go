package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func opencodeTestComposer(input string) *peekResult {
	row := "  ┃"
	cursor := "  ┃  "
	if input != "" {
		row = "  ┃  " + input
		if !opencodePlaceholder(input) {
			cursor = row
		}
	}
	return &peekResult{
		Title: "OpenCode",
		Lines: []string{
			"  ┃                                                                                        Old title",
			"  ┃  /rename Old",
			"  ┃",
			"  ┃",
			row,
			"  ┃",
			"  ┃  Build · Mistral 5 Flash Mistral                                                       /~:main",
			"  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀",
			"                                                            tab agents  ctrl+p commands    • OpenCode 1.4.14",
		},
		Width:        131,
		CursorRow:    5,
		CursorPrefix: cursor,
	}
}

func opencodeTestDialog(text string, placeholder bool) *peekResult {
	const left = "                                      "
	title := left + "Rename Session                                       esc"
	right := utf8.RuneCountInString(title[:strings.LastIndex(title, "esc")]) + 3
	shown := text
	if placeholder {
		shown = "Enter text"
	}
	input := left + shown
	if padding := right - utf8.RuneCountInString(input); padding > 0 {
		input += strings.Repeat(" ", padding)
	}
	input += "text-mode Connected"
	lines := make([]string, 15)
	lines[8] = title
	lines[10] = input
	lines[14] = left + "enter submit"
	cursor := left + text
	if placeholder {
		cursor = left
	}
	return &peekResult{Lines: lines, Width: 131, CursorRow: 11, CursorPrefix: cursor}
}

func TestOpenCodeRenameComposer(t *testing.T) {
	empty := opencodeTestComposer("")
	if !renameInputReady("opencode", empty) {
		t.Fatal("empty OpenCode session composer was not accepted")
	}
	if opencodeComposerPlaceholder(empty.Lines) {
		t.Fatal("empty session composer looked like the home screen")
	}
	home := opencodeTestComposer(`Ask anything... "Fix a TODO in the codebase"`)
	if !opencodeComposerPlaceholder(home.Lines) {
		t.Fatal("OpenCode home placeholder was not recognised")
	}
	draft := opencodeTestComposer("unfinished")
	if renameInputReady("opencode", draft) {
		t.Fatal("OpenCode draft was accepted for rename")
	}
	if !exactRenameInput("opencode", draft, "unfinished", false) || !exactRenameInput("opencode", draft, "unfinished", true) {
		t.Fatal("exact OpenCode input was not recognised")
	}
	if exactRenameInput("opencode", draft, "Other", false) {
		t.Fatal("mismatched OpenCode input was accepted")
	}
	multiline := opencodeTestComposer("unfinished")
	multiline.Lines[3] = "  ┃  earlier line"
	if exactRenameInput("opencode", multiline, "unfinished", false) {
		t.Fatal("multiline OpenCode draft was accepted as single-line input")
	}
}

func TestOpenCodeRenameDialogDraft(t *testing.T) {
	const old = "New session - 2026-12-31T15:09:07.935Z"
	if draft, ok := opencodeDialogDraft(opencodeTestDialog(old, false)); !ok || draft != old {
		t.Fatalf("initial dialog draft %q, %v", draft, ok)
	}
	if draft, ok := opencodeDialogDraft(opencodeTestDialog("", true)); !ok || draft != "" {
		t.Fatalf("empty dialog draft %q, %v", draft, ok)
	}
	if draft, ok := opencodeDialogDraft(opencodeTestDialog("OpenCode Rename Test", false)); !ok || draft != "OpenCode Rename Test" {
		t.Fatalf("typed dialog draft %q, %v", draft, ok)
	}
	wrapped := opencodeTestDialog("OpenCode Rename Test", false)
	wrapped.CursorRow++
	if _, ok := opencodeDialogDraft(wrapped); ok {
		t.Fatal("wrapped dialog input was accepted")
	}
	moved := opencodeTestDialog("OpenCode Rename Test", false)
	moved.CursorPrefix = "                                      Other"
	if _, ok := opencodeDialogDraft(moved); ok {
		t.Fatal("mismatched dialog cursor was accepted")
	}
}

func TestWatchRenameOpenCodeSuccess(t *testing.T) {
	const name = "OpenCode Rename Test"
	before := opencodeTestComposer("")
	after := opencodeTestComposer("")
	after.Title = "OC | " + name
	after.Lines[0] = "  ┃                                                                                        " + name
	frames := []*peekResult{before, opencodeTestDialog("Old title", false), opencodeTestDialog("", true), opencodeTestDialog(name, false), after}
	reads := 0
	read := func() (*peekResult, error) {
		if reads >= len(frames) {
			t.Fatal("unexpected extra screen read")
		}
		frame := frames[reads]
		reads++
		return frame, nil
	}
	var writes [][]inputRecord
	write := func(records []inputRecord) error {
		writes = append(writes, records)
		return nil
	}
	title, err := watchRenameOpenCode(name, func() error { return nil }, read, write, func() error { return nil })
	if err != nil || title != "OC | "+name {
		t.Fatalf("title %q, err %v", title, err)
	}
	if len(writes) != 4 {
		t.Fatalf("got %d writes, want ctrl-r, ctrl-u, text and enter", len(writes))
	}
	if writes[0][0].VK != 0x52 || writes[0][0].Ctrl != leftCtrlPressed {
		t.Fatal("native rename did not start with Ctrl+R")
	}
	if writes[1][0].VK != 0x55 || writes[3][0].VK != 0x0D {
		t.Fatal("dialog clear or submit key missing")
	}
}

func TestWatchRenameOpenCodeRefusals(t *testing.T) {
	busy := opencodeTestComposer("")
	busy.Lines[1] = "  ⠋ Working · esc to interrupt"
	draft := opencodeTestComposer("unfinished")
	home := opencodeTestComposer(`Ask anything... "Fix a TODO in the codebase"`)
	for _, tc := range []struct {
		name  string
		frame *peekResult
		want  string
	}{
		{"busy", busy, watchRenameBusy},
		{"draft", draft, watchRenameDraft},
		{"home", home, errOpenCodeNoSession.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := 0
			_, err := watchRenameOpenCode("Probe", func() error { return nil },
				func() (*peekResult, error) { return tc.frame, nil },
				func([]inputRecord) error { writes++; return nil },
				func() error { return context.DeadlineExceeded })
			if err == nil || err.Error() != tc.want || writes != 0 {
				t.Fatalf("err %v, writes %d", err, writes)
			}
		})
	}
}

func TestWatchRenameOpenCodeRejectsChangedInput(t *testing.T) {
	frames := []*peekResult{opencodeTestComposer(""), opencodeTestDialog("Old title", false), opencodeTestDialog("", true), opencodeTestDialog("Other", false)}
	reads, pauses, enters := 0, 0, 0
	read := func() (*peekResult, error) {
		frame := frames[reads]
		reads++
		return frame, nil
	}
	pause := func() error {
		pauses++
		if pauses >= 4 {
			return context.DeadlineExceeded
		}
		return nil
	}
	write := func(records []inputRecord) error {
		if records[0].VK == 0x0D {
			enters++
		}
		return nil
	}
	_, err := watchRenameOpenCode("Probe", func() error { return nil }, read, write, pause)
	if !errors.Is(err, errRenameChanged) || enters != 0 {
		t.Fatalf("err %v, enters %d", err, enters)
	}
}

func TestWatchRenameOpenCodeRequiresSavedTitle(t *testing.T) {
	const name = "Probe"
	after := opencodeTestComposer("")
	after.Title = "OC | " + name // The header still says Old title.
	frames := []*peekResult{opencodeTestComposer(""), opencodeTestDialog("Old title", false), opencodeTestDialog("", true), opencodeTestDialog(name, false), after}
	reads, pauses, enters := 0, 0, 0
	read := func() (*peekResult, error) {
		frame := frames[reads]
		reads++
		return frame, nil
	}
	pause := func() error {
		pauses++
		if pauses >= 5 {
			return context.DeadlineExceeded
		}
		return nil
	}
	write := func(records []inputRecord) error {
		if records[0].VK == 0x0D {
			enters++
		}
		return nil
	}
	_, err := watchRenameOpenCode(name, func() error { return nil }, read, write, pause)
	if !errors.Is(err, errRenameUnconfirmed) || enters != 1 {
		t.Fatalf("err %v, enters %d", err, enters)
	}
}
