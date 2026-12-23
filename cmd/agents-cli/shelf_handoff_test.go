//go:build windows

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// When this test executable is copied as codex.exe it acts as a disposable
// harness and records the working directory and the history it could read.
func init() {
	if filepath.Base(os.Args[0]) != "codex.exe" || os.Getenv("SHELF_TEST_RECEIPT") == "" || len(os.Args) != 2 {
		return
	}
	_, path, ok := strings.Cut(os.Args[1], "history: ")
	if !ok {
		os.Exit(2)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		os.Exit(3)
	}
	cwd, _ := os.Getwd()
	if os.WriteFile(os.Getenv("SHELF_TEST_RECEIPT"), append([]byte(cwd+"\n"), data...), 0600) != nil {
		os.Exit(4)
	}
	os.Exit(0)
}

func TestShelfHandoffLaunch(t *testing.T) {
	root := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "codex.exe"), bin, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root)
	receipt := filepath.Join(root, "receipt")
	t.Setenv("SHELF_TEST_RECEIPT", receipt)
	id := "11111111-1111-4111-8111-111111111111"
	folder := filepath.Join(root, "projects", "sample")
	if err = os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(folder, id+".jsonl"), []byte(`{"type":"user","message":{"role":"user","content":"disposable conversation"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	e := shelfEntry{ID: "test", Conversation: id, Tool: "claude", State: "shelved", Directory: folder, Env: []string{"CLAUDE_CONFIG_DIR=" + root}}
	if err = shelfStore(root, e); err != nil {
		t.Fatal(err)
	}
	if err = shelfResumeWith(root, e.ID, "codex"); err != nil {
		t.Fatal(err)
	}
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
		data, err := os.ReadFile(receipt)
		if err == nil && strings.Contains(string(data), "disposable conversation") && strings.HasPrefix(string(data), folder+"\n") {
			entries, err := shelfRead(root)
			if err != nil || len(entries) != 1 || entries[0].State != "shelved" {
				t.Fatal("original shelf changed")
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("missing launch receipt with working folder and transcript")
}

func TestShelfExportConversation(t *testing.T) {
	for _, tc := range []struct{ source, transcript string }{
		{"claude", `{"type":"user","message":{"role":"user","content":"first"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"private"},{"type":"text","text":"last"}]}}`},
		{"codex", `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"first"}]}}
{"type":"response_item","payload":{"type":"reasoning","content":"private"}}
{"type":"response_item","payload":{"type":"function_call_output","output":"tool result"}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"last"}]}}`},
	} {
		var out bytes.Buffer
		if err := shelfExportConversation(strings.NewReader(tc.transcript), &out, tc.source); err != nil {
			t.Fatal(err)
		}
		result := out.String()
		if !strings.Contains(result, "first") || !strings.Contains(result, "last") || strings.Contains(result, "private") || (tc.source == "codex" && !strings.Contains(result, "tool result")) {
			t.Fatalf("%s export: %s", tc.source, result)
		}
	}
}
