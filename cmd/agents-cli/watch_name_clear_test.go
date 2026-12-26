//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClaudeClearedFrom(t *testing.T) {
	const (
		first   = "11111111-1111-4111-8111-111111111111"
		second  = "22222222-2222-4222-8222-222222222222"
		third   = "33333333-3333-4333-8333-333333333333"
		forked  = "44444444-4444-4444-8444-444444444444"
		quoting = "55555555-5555-4555-8555-555555555555"
		missing = "66666666-6666-4666-8666-666666666666"
	)
	base := t.TempDir()
	dir := filepath.Join(base, "projects", "C--work")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	derived := func(id, parent, via string) string {
		return `{"type":"derived-from","v":1,"sessionId":"` + id + `","sessions":[{"type":"claude_code_session","id":"` + parent + `","via":"` + via + `"}]}` + "\n"
	}
	title := `{"type":"custom-title","customTitle":"DEMO"}` + "\n"
	for id, text := range map[string]string{
		first:   title,
		second:  title + derived(second, first, "clear"),
		third:   title + derived(third, second, "clear"),
		forked:  title + derived(forked, first, "fork"),
		quoting: title + derived(second, first, "clear"), // Another session's record proves nothing here.
	} {
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, current, earlier string
		want                   bool
	}{
		{"one clear", second, first, true},
		{"two clears", third, first, true},
		{"unrelated conversation", first, second, false},
		{"fork", forked, first, false},
		{"foreign record", quoting, first, false},
		{"transcript not written yet", missing, first, false},
		{"unsafe id", `..\\x`, first, false},
	} {
		if got := claudeClearedFrom(base, tc.current, tc.earlier); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
