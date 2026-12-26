//go:build windows

package main

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"
)

// Opt-in, on a disposable Claude console that is running /clear. The caller
// supplies its root PID, the conversation reviewed before the clear and the
// name to apply. AGENTS_TEST_CLAUDE_CLEAR_REFUSE expects a refusal instead.
func TestClaudeRenameFollowsLiveClear(t *testing.T) {
	ref := os.Getenv("AGENTS_TEST_CLAUDE_CLEAR_PID")
	if ref == "" {
		t.Skip("requires a disposable Claude session")
	}
	dir, err := watchDirectory(parsed{})
	if err != nil {
		t.Fatal(err)
	}
	_, s, err := watchLookupActionTarget(dir, ref)
	if err != nil || s.Tool != "claude" || strconv.FormatUint(uint64(s.PID), 10) != ref {
		t.Fatalf("disposable PID mismatch: %v", err)
	}
	t.Setenv("AGENTS_CLI_TEST_NAME_HELPER", "1")
	name := os.Getenv("AGENTS_TEST_CLAUDE_CLEAR_NAME")
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	err = watchFinishRename(ctx, os.Args[0], watchNameReview{
		Action: "accept", Dir: t.TempDir(), Sample: s, Name: name, RenameSession: true,
		Conversation: os.Getenv("AGENTS_TEST_CLAUDE_CLEAR_FROM"),
	})
	if os.Getenv("AGENTS_TEST_CLAUDE_CLEAR_REFUSE") != "" {
		if err == nil || err.Error() != watchRenameConversation {
			t.Fatalf("unrelated conversation must be refused: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	r, err := peek(s.PID, 0)
	if err != nil || claudeBorderSessionName(r.Lines) != name {
		t.Fatalf("name not shown after clear: %v", err)
	}
}
