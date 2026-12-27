package main

import "testing"

func TestDimComposerText(t *testing.T) {
	grey := consoleCell{char: 'a', attributes: 8}
	typed := consoleCell{char: 'b', attributes: 7}
	space := consoleCell{char: ' ', attributes: 7}
	if !dimComposerText([]consoleCell{grey, space, grey, space}) {
		t.Error("grey suggestion with spaces")
	}
	for _, cells := range [][]consoleCell{{space}, {typed}, {grey, typed}, {typed, grey}} {
		if dimComposerText(cells) {
			t.Errorf("not entirely grey: %v", cells)
		}
	}
}

func TestRenameClaudeGhost(t *testing.T) {
	ghost := &peekResult{Lines: []string{"──── old ─", "❯ add tests", "────", "auto mode on"}, ComposerStartRow: 2, ComposerDim: true}
	empty := &peekResult{Lines: []string{"──── old ─", "❯ ", "────", "auto mode on"}, ComposerStartRow: 2}
	home := *ghost
	home.ComposerDim = false
	end := home
	end.ComposerStartRow = 0
	placeholder := home
	placeholder.Lines = []string{"──── old ─", `❯ Try "add tests"`, "────", "auto mode on"}
	starter := placeholder
	starter.ComposerDim = true
	for _, tc := range []struct {
		name           string
		initial, fresh *peekResult
		allowed        bool
	}{
		{"ghost at review", ghost, empty, true},
		{"ghost before staging", empty, ghost, true},
		{"ghost both reads", ghost, ghost, true},
		{"grey starter", &starter, &starter, true},
		{"typed placeholder at Home", &placeholder, &placeholder, false},
		{"owner at Home", &home, &home, false},
		{"owner at end", &end, &end, false},
		{"owner replaces ghost", ghost, &home, false},
		{"owner starts typing", empty, &end, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads, sends := 0, 0
			read := func() (*peekResult, error) {
				reads++
				switch reads {
				case 1:
					return tc.initial, nil
				case 2:
					return tc.fresh, nil
				}
				return &peekResult{Title: "New"}, nil
			}
			send := guardRenameSend("claude", read, func(text string) (bool, error) {
				sends++
				if text != "/rename New" {
					t.Fatal(text)
				}
				return true, nil
			})
			ok := func() error { return nil }
			_, err := watchRenameHarness("claude", "New", ok, read, send, ok)
			if tc.allowed {
				if err != nil || sends != 1 {
					t.Fatalf("reads=%d sends=%d err=%v", reads, sends, err)
				}
			} else if err == nil || err.Error() != watchRenameDraft || sends != 0 {
				t.Fatalf("draft guard: sends=%d err=%v", sends, err)
			}
		})
	}
}
