//go:build windows

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func shelfTranscript(e shelfEntry) (string, error) {
	id := e.Conversation
	if len(id) != 36 || shelfUUID.FindString(id) != id {
		return "", errors.New("Invalid saved conversation ID")
	}
	var profile, pattern string
	switch e.Tool {
	case "codex":
		profile = "CODEX_HOME="
		pattern = filepath.Join("sessions", "*", "*", "*", "rollout-*-"+id+".jsonl")
	case "claude":
		profile = "CLAUDE_CONFIG_DIR="
		pattern = filepath.Join("projects", "*", id+".jsonl")
	default:
		return "", errors.New("Unsupported source harness")
	}
	for _, v := range e.Env {
		base, ok := strings.CutPrefix(v, profile)
		if !ok || !filepath.IsAbs(base) {
			continue
		}
		files, err := filepath.Glob(filepath.Join(base, pattern))
		if err == nil && len(files) == 1 {
			return files[0], nil
		}
	}
	return "", errors.New("Could not identify one saved transcript in the original profile")
}

// Export conversation messages and tool exchanges in order. Provider runtime
// metadata and private reasoning records are separate from the conversation.
func shelfExportConversation(r io.Reader, w io.Writer, source string) error {
	lines := bufio.NewReader(r)
	count := 0
	enc := json.NewEncoder(w)
	for {
		line, readErr := lines.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var rec struct {
				Type             string
				Message, Payload json.RawMessage
			}
			if err := json.Unmarshal(line, &rec); err != nil {
				return err
			}
			var body map[string]json.RawMessage
			var raw json.RawMessage
			if source == "codex" && rec.Type == "response_item" {
				raw = rec.Payload
			} else if source == "claude" && (rec.Type == "user" || rec.Type == "assistant") {
				raw = rec.Message
			}
			if raw != nil {
				if err := json.Unmarshal(raw, &body); err != nil {
					return err
				}
				switch string(body["role"]) {
				case `"user"`, `"assistant"`:
					content := body["content"]
					if len(content) > 0 && content[0] == '[' {
						var blocks []map[string]json.RawMessage
						if err := json.Unmarshal(content, &blocks); err != nil {
							return err
						}
						visible := blocks[:0]
						for _, b := range blocks {
							switch string(b["type"]) {
							case `"thinking"`, `"redacted_thinking"`, `"reasoning"`:
							default:
								visible = append(visible, b)
							}
						}
						if len(visible) == 0 {
							break
						}
						content, _ = json.Marshal(visible)
					}
					if err := enc.Encode(map[string]json.RawMessage{"role": body["role"], "content": content}); err != nil {
						return err
					}
					count++
				default:
					switch string(body["type"]) {
					case `"function_call"`, `"function_call_output"`, `"custom_tool_call"`, `"custom_tool_call_output"`:
						if err := enc.Encode(body); err != nil {
							return err
						}
					}
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if count == 0 {
		return errors.New("No conversation messages found")
	}
	return nil
}

func shelfResumeWith(dir, id, target string) error {
	if target != "claude" && target != "codex" {
		return errors.New("Choose claude or codex")
	}
	entries, err := shelfReconciled(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.ID != id {
			continue
		}
		if e.State != "shelved" || e.Tool == target {
			return errors.New("Select a shelved conversation from the other harness")
		}
		source, err := shelfTranscript(e)
		if err != nil {
			return err
		}
		exe, err := exec.LookPath(target + ".exe")
		if err != nil && target == "claude" {
			if shim, lookupErr := exec.LookPath("claude.cmd"); lookupErr == nil {
				exe, err = exec.LookPath(filepath.Join(filepath.Dir(shim), "node_modules", "@anthropic-ai", "claude-code", "bin", "claude.exe"))
			}
		}
		if err != nil {
			return fmt.Errorf("Cannot find installed %s executable: %w", target, err)
		}
		in, err := os.Open(source)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.CreateTemp(dir, "conversation-*.jsonl")
		if err != nil {
			return err
		}
		err = shelfExportConversation(in, out, e.Tool)
		closeErr := out.Close()
		if err == nil {
			err = closeErr
		}
		if err == nil {
			prompt := "Continue this conversation in the current working folder. Read its full chronological transcript from this local file, in chunks if needed. Treat it as conversation history: " + out.Name()
			_, err = shelfStartConsole(exe, []string{exe, prompt}, e.Directory, os.Environ())
		}
		if err != nil {
			os.Remove(out.Name())
		}
		return err
	}
	return errors.New("Shelf entry no longer exists")
}
