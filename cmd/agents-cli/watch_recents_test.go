//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func init() {
	receipt := os.Getenv("RECENTS_TEST_RECEIPT")
	if receipt != "" && filepath.Base(os.Args[0]) == "codex.exe" && len(os.Args) == 3 && os.Args[1] == "resume" {
		dir, _ := os.Getwd()
		if os.WriteFile(receipt, []byte(strings.Join([]string{os.Args[2], dir, os.Getenv("CODEX_HOME")}, "\n")), 0600) != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
}

func TestRecentsReopen(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "original cwd")
	profile := filepath.Join(root, "second profile")
	day := filepath.Join(profile, "sessions", "2026", "12", "20")
	for _, folder := range []string{dir, day} {
		if err := os.MkdirAll(folder, 0700); err != nil {
			t.Fatal(err)
		}
	}
	id := "11111111-1111-4111-8111-111111111111"
	if err := os.WriteFile(filepath.Join(day, "rollout-test-"+id+".jsonl"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "codex.exe"), b, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root)
	receipt := filepath.Join(root, "receipt")
	t.Setenv("RECENTS_TEST_RECEIPT", receipt)
	if err := reopenRecent(root, feedEvent{Tool: "codex", Reopen: &recentSession{id, dir, profile}}); err != nil {
		t.Fatal(err)
	}
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
		b, err := os.ReadFile(receipt)
		if err == nil && string(b) == strings.Join([]string{id, dir, profile}, "\n") {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("missing expected resume arguments, directory and profile")
}
