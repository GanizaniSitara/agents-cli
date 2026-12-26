package main

import (
	"context"
	"errors"
	"os"
	"time"
)

func cmdRename(args []string) error {
	p, err := parseArgs(args)
	if err != nil {
		return err
	}
	if len(p.pos) != 2 || p.pos[0] != "self" || !watchValidName(p.pos[1]) {
		return errors.New("usage: agents-cli rename self \"name\" (1–80 characters without paths or control characters)")
	}
	dir, err := watchDirectory(p)
	if err != nil {
		return err
	}
	receipt, sample, err := watchLookupActionTarget(dir, "self")
	if err != nil {
		return err
	}
	action := watchSessionAction{Action: "rename", Sample: sample, Name: p.pos[1]}
	if sample.Tool == "claude" {
		_, record, err := claudeSessionRecord(sample)
		if err != nil {
			return err
		}
		action.Conversation = record.SessionID
	}
	if err := deliverSessionAction(receipt.PID, action); err != nil {
		return err
	}
	emit(map[string]interface{}{"queued": true, "pid": sample.PID, "tool": sample.Tool, "name": action.Name, "native_rename": watchHarnessRenameSupported(sample.Tool)})
	return nil
}

func (a *watchApp) queueSelfRename(s watchSample, action watchSessionAction) bool {
	if !watchValidName(action.Name) || s.PollingMuted || s.ReadOnly {
		return false
	}
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	review := watchNameReview{Action: "accept", FromSelf: true, Dir: a.dir, Sample: s, Name: action.Name, Conversation: action.Conversation, RenameSession: watchHarnessRenameSupported(s.Tool)}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		_ = watchFinishRename(ctx, exe, review)
	}()
	return true
}
