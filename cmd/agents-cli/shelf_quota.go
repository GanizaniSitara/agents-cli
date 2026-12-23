//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Match the submitted prompt immediately before the quota banner. The
// composer below it can contain an unrelated unsent draft.
func shelfQuotaPrompt(lines []string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "■") || !quotaAlert.MatchString(strings.TrimSpace(strings.TrimPrefix(line, "■"))) {
			continue
		}
		end := i
		for j := i - 1; j >= 0; j-- {
			text := strings.TrimSpace(lines[j])
			if text == "" {
				if end != i {
					break
				}
				continue
			}
			end = j
			if strings.HasPrefix(text, "› ") {
				return strings.Join(strings.Fields(strings.TrimPrefix(strings.TrimSpace(strings.Join(lines[j:i], " ")), "› ")), " ")
			}
		}
		return ""
	}
	return ""
}

func shelfLastPrompt(data []byte) string {
	lines := bytes.Split(data, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		var r struct {
			Type    string
			Payload struct {
				Role    string
				Content []struct{ Type, Text string }
			}
		}
		if json.Unmarshal(lines[i], &r) != nil || r.Type != "response_item" || r.Payload.Role != "user" {
			continue
		}
		if len(r.Payload.Content) == 1 && r.Payload.Content[0].Type == "input_text" {
			return strings.Join(strings.Fields(r.Payload.Content[0].Text), " ")
		}
		return ""
	}
	return ""
}

func shelfQuotaTranscript(s watchSample) (recentSession, error) {
	p, err := peek(s.PID, 0)
	if err != nil {
		return recentSession{}, err
	}
	return shelfMatchQuota(s, p.Lines)
}

func shelfMatchQuota(s watchSample, lines []string) (recentSession, error) {
	prompt := shelfQuotaPrompt(lines)
	var found recentSession
	if prompt != "" {
		for _, r := range recentCodexMatches(s.Home, feedEvent{Name: s.Title, Time: time.Now().Format(time.RFC3339Nano)}) {
			path, err := shelfTranscript(shelfEntry{Tool: "codex", Conversation: r.Conversation, Env: []string{"CODEX_HOME=" + r.Profile}})
			if err != nil || shelfLastPrompt(subscriptionFileTail(path, 2<<20)) != prompt {
				continue
			}
			if found.Conversation != "" {
				return recentSession{}, errors.New("Multiple saved conversations match this quota screen")
			}
			found = r
		}
	}
	if found.Conversation == "" {
		return found, errors.New("Could not match the quota screen to a saved conversation")
	}
	return found, nil
}
