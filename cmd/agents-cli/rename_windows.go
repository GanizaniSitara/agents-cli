package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

func cmdRename(args []string) error {
	p, err := parseArgs(args)
	if err != nil {
		return err
	}
	if len(p.pos) != 2 || !watchValidName(p.pos[1]) {
		return errors.New("usage: agents-cli rename self|<ref> \"name\" (1–80 characters without paths or control characters)")
	}
	dir, err := watchDirectory(p)
	if err != nil {
		return err
	}
	receipt, sample, err := watchLookupActionTarget(dir, p.pos[0])
	if err != nil {
		return err
	}
	action := watchSessionAction{Action: "rename", Sample: sample, Name: p.pos[1]}
	if sample.ReadOnly || sample.PollingMuted {
		return errors.New("selected session is read-only or muted")
	}
	if sample.Tool == "claude" {
		_, record, err := claudeSessionRecord(sample)
		if err != nil {
			return err
		}
		action.Conversation = record.SessionID
	}
	if p.pos[0] != "self" {
		if !watchHarnessRenameSupported(sample.Tool) {
			return fmt.Errorf("native session rename is unavailable for %s", sample.Tool)
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		review := watchNameReview{Action: "accept", Dir: dir, Sample: sample, Name: action.Name, Conversation: action.Conversation, RenameSession: true}
		payload, err := json.Marshal(review)
		if err != nil {
			return err
		}
		cmd := helperCommand(operationContext, exe, string(payload), "name-apply", strconv.FormatUint(uint64(sample.PID), 10))
		out, err := cmd.Output()
		if err != nil {
			return err
		}
		if err := helperErr(out); err != nil {
			return err
		}
		if err := watchSaveName(dir, sample, watchNameRecord{Name: action.Name}); err != nil {
			return fmt.Errorf("session and window renamed, saving watcher name: %w", err)
		}
		emit(map[string]any{"renamed": true, "pid": sample.PID, "tool": sample.Tool, "name": action.Name})
		return nil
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
