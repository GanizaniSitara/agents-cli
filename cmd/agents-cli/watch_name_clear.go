//go:build windows

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Claude can publish the new session ID before its transcript, so allow the
// lineage record a few seconds to appear.
const watchClearLineageWait = 10 * time.Second

// watchClearedConversation returns the live conversation when it descends from
// the reviewed one through /clear alone, or "" when it does not.
func watchClearedConversation(ctx context.Context, r watchNameReview) string {
	if r.Sample.Tool != "claude" || r.Conversation == "" {
		return ""
	}
	deadline := time.Now().Add(watchClearLineageWait)
	for {
		base, record, err := claudeSessionRecord(r.Sample)
		if err == nil && claudeClearedFrom(base, record.SessionID, r.Conversation) {
			return record.SessionID
		}
		if time.Now().After(deadline) {
			return ""
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// claudeClearedFrom follows consecutive clears from current back to earlier.
func claudeClearedFrom(base, current, earlier string) bool {
	for i := 0; i < 8; i++ {
		current = claudeClearParent(base, current)
		if current == "" || current == earlier {
			return current != ""
		}
	}
	return false
}

// claudeClearParent reads the lineage record Claude writes at the top of a
// transcript: the conversation that /clear replaced, if that is how it began.
func claudeClearParent(base, id string) string {
	if !watchRecordID(id) {
		return ""
	}
	paths, _ := filepath.Glob(filepath.Join(base, "projects", "*", id+".jsonl"))
	if len(paths) != 1 {
		return ""
	}
	f, err := os.Open(paths[0])
	if err != nil {
		return ""
	}
	defer f.Close()
	lines := bufio.NewReader(io.LimitReader(f, 1<<20))
	for {
		line, err := lines.ReadBytes('\n')
		var row struct {
			Type      string `json:"type"`
			SessionID string `json:"sessionId"`
			Sessions  []struct {
				ID  string `json:"id"`
				Via string `json:"via"`
			} `json:"sessions"`
		}
		if json.Unmarshal(line, &row) == nil && row.Type == "derived-from" && row.SessionID == id {
			for _, s := range row.Sessions {
				if s.Via == "clear" && watchRecordID(s.ID) {
					return s.ID
				}
			}
			return ""
		}
		if err != nil {
			return ""
		}
	}
}
