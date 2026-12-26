package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"
)

func cmdRename(args []string) error {
	if len(args) != 2 || args[0] != "self" || !watchValidName(args[1]) {
		return errors.New("usage: agents-cli rename self \"name\" (1–80 characters without paths or control characters)")
	}
	dir, err := watchDirectory(parsed{})
	if err != nil {
		return err
	}
	_, sample, err := watchActionTarget(dir, "self")
	if err != nil {
		return err
	}
	review := watchNameReview{Action: "accept", Dir: dir, Sample: sample, Name: args[1], RenameSession: watchHarnessRenameSupported(sample.Tool)}
	if sample.Tool == "claude" {
		_, record, err := claudeSessionRecord(sample)
		if err != nil {
			return err
		}
		review.Conversation = record.SessionID
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	payload, err := json.Marshal(review)
	if err != nil {
		return err
	}
	worker := watchBackgroundCommand(exe, []string{"_rename-after-turn", string(payload)}, nil)
	if err := worker.Start(); err != nil {
		return err
	}
	defer worker.Process.Release()
	emit(map[string]interface{}{"queued": true, "pid": sample.PID, "tool": sample.Tool, "name": review.Name, "native_rename": review.RenameSession})
	return nil
}

func finishSelfRename(payload string) error {
	var review watchNameReview
	if err := json.Unmarshal([]byte(payload), &review); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	return watchFinishRename(ctx, exe, review)
}
