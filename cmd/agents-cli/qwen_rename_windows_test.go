//go:build windows

package main

import "testing"

func qwenRenameFrame(text string) *peekResult {
	row := "*   Type your message or @path/to/file"
	cursor := "* "
	if text != "" {
		row = "* " + text
		cursor = row
	}
	return &peekResult{
		Lines: []string{
			"────────────────",
			row,
			"────────────────",
			"  ➜ project · git:(main)",
			"  YOLO mode (tab to cycle)",
		},
		Width:        80,
		CursorRow:    2,
		CursorPrefix: cursor,
	}
}

func TestQwenRenameComposer(t *testing.T) {
	if !renameInputReady("qwen", qwenRenameFrame("")) {
		t.Fatal("empty Qwen placeholder was not accepted as an idle composer")
	}
	if renameInputReady("qwen", qwenRenameFrame("unfinished")) {
		t.Fatal("Qwen draft was accepted for rename")
	}
	if !exactRenameInput("qwen", qwenRenameFrame("/rename Example"), "/rename Example", false) {
		t.Fatal("Qwen rename input was not recognised")
	}
	if exactRenameInput("qwen", qwenRenameFrame("/rename Example"), "/rename Other", false) {
		t.Fatal("mismatched Qwen rename input was accepted")
	}
}

func TestQwenRenameConfirmation(t *testing.T) {
	lines := []string{
		"  > /rename Probe",
		"  ●︎ Session renamed to \"Probe\"",
		"",
		"──────────────── Probe ────────",
		"*   Type your message or @path/to/file",
		"────────────────",
		"  YOLO mode (tab to cycle)",
	}
	if !watchHarnessRenameConfirmed("qwen", "Probe", lines) {
		t.Fatal("Qwen native rename confirmation missing")
	}
	if watchHarnessRenameConfirmed("qwen", "Other", lines) {
		t.Fatal("mismatched Qwen rename confirmation was accepted")
	}
	if watchHarnessRenameConfirmed("qwen", "Probe", []string{"*   Type your message or @path/to/file"}) {
		t.Fatal("Qwen placeholder confirmed a rename")
	}
	if !watchRenameTitleExpected("qwen", "Qwen - project   ", "Qwen Verified Test   ", "Qwen Verified Test") {
		t.Fatal("Qwen space-padded native title was rejected")
	}
	if watchRenameTitleExpected("qwen", "Old", "Other   ", "Qwen Verified Test") {
		t.Fatal("unrelated Qwen title was accepted")
	}
}

func TestQwenRenameTrailingCursorMarker(t *testing.T) {
	for _, suffix := range []string{"\u200b", " \u200b"} {
		frame := qwenRenameFrame("/rename Example")
		frame.Lines[1] += suffix
		if !exactRenameInput("qwen", frame, "/rename Example", false) {
			t.Fatalf("Qwen trailing cursor marker %q broke input verification", suffix)
		}
		if !exactRenameInput("qwen", frame, "/rename Example", true) {
			t.Fatalf("Qwen trailing cursor marker %q broke cleanup verification", suffix)
		}
		lines := []string{"* /rename Example" + suffix, `Session renamed to "Example"`}
		if !watchHarnessRenameConfirmed("qwen", "Example", lines) {
			t.Fatalf("Qwen trailing cursor marker %q broke confirmation", suffix)
		}
	}
}
