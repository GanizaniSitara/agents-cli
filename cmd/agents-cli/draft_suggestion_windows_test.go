package main

import "testing"

func TestSendOverClaudeSuggestion(t *testing.T) {
	frame := func(rows ...string) []string {
		return append(append([]string{"──── Work ─"}, rows...), "────────", "auto mode on")
	}
	for _, tc := range []struct {
		name    string
		tool    string
		r       peekResult
		allowed bool
	}{
		{"grey suggestion", "claude", peekResult{Lines: frame("❯ run the tests"), ComposerStartRow: 2, ComposerDim: true}, true},
		{"grey suggestion while busy", "claude", peekResult{Lines: append([]string{"✽ Thinking… (6s · esc to interrupt)"}, frame("❯ run the tests")...), ComposerStartRow: 3, ComposerDim: true}, true},
		{"empty", "claude", peekResult{Lines: frame("❯ "), ComposerStartRow: 2}, true},
		{"typed, caret at end", "claude", peekResult{Lines: frame("❯ run the tests")}, false},
		{"typed, caret at Home", "claude", peekResult{Lines: frame("❯ run the tests"), ComposerStartRow: 2}, false},
		{"grey first row, more below", "claude", peekResult{Lines: frame("❯ run the tests", "  and commit"), ComposerStartRow: 2, ComposerDim: true}, false},
		{"caret on another row", "claude", peekResult{Lines: frame("❯ run the tests"), ComposerStartRow: 1, ComposerDim: true}, false},
		{"grey text in another tool", "other", peekResult{Lines: []string{"> run the tests"}, ComposerStartRow: 1, ComposerDim: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := guardScreenDraft(tc.tool, &tc.r)
			if tc.allowed && err != nil {
				t.Fatal(err)
			}
			if !tc.allowed && (err == nil || err.Error() != "composer has a draft") {
				t.Fatalf("draft not protected: %v", err)
			}
		})
	}
}
