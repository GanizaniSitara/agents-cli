//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type watchSessionAction struct {
	Name         string      `json:"name,omitempty"`
	Conversation string      `json:"conversation,omitempty"`
	Action       string      `json:"action"`
	Sample       watchSample `json:"sample"`
}

type watchCopyData struct {
	Tag  uintptr
	Size uint32
	Data uintptr
}

const watchSessionActionTag = 0x4147504b

// A daemon-hosted Codex tool call is not a child of its interactive console.
// Use the exact thread ID in that case, never a title or the foreground window.
func watchResolveSelf(rows []watchEntry, root uint32, thread string, command func(uint32) string) (watchSample, error) {
	var found []watchSample
	for _, row := range rows {
		s := row.Sample
		match := s.PID == root && (thread == "" || s.Tool == "codex")
		if thread != "" && s.Tool == "codex" {
			match = match || s.ThreadID == thread || s.SessionID == thread
			if !match {
				args, err := windows.DecomposeCommandLine(command(s.AgentPID))
				if err == nil {
					for i := 1; i+1 < len(args); i++ {
						if args[i] == "resume" && args[i+1] == thread {
							match = true
						}
					}
				}
			}
		}
		if match {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		return watchSample{}, errors.New("Cannot identify this session uniquely; use an explicit PID from agents-cli watch list")
	}
	return found[0], nil
}

func watchActionTarget(dir, ref string) (watchReceipt, watchSample, error) {
	receipt, sample, err := watchLookupActionTarget(dir, ref)
	if err == nil {
		err = shelfSource(sample)
	}
	return receipt, sample, err
}

func watchLookupActionTarget(dir, ref string) (watchReceipt, watchSample, error) {
	var receipt watchReceipt
	b, err := os.ReadFile(dir + string(os.PathSeparator) + "status.json")
	if err != nil {
		return receipt, watchSample{}, err
	}
	if err = json.Unmarshal(b, &receipt); err != nil {
		return receipt, watchSample{}, err
	}
	if !shelfAlive(receipt.PID, receipt.Started) || time.Since(receipt.Updated) > 10*time.Second {
		return receipt, watchSample{}, errors.New("Watcher is not running or its status is stale")
	}
	var sample watchSample
	if ref == "self" {
		processes, err := snapshot()
		if err != nil {
			return receipt, sample, err
		}
		processes.fillCmd(nil)
		sample, err = watchResolveSelf(receipt.Sessions, processes.selfRoot(), os.Getenv("CODEX_THREAD_ID"), commandLine)
		if err != nil {
			return receipt, sample, err
		}
	} else {
		var sessions []Session
		for _, row := range receipt.Sessions {
			sessions = append(sessions, row.Sample.Session)
		}
		s, err := resolve(ref, sessions)
		if err != nil {
			return receipt, sample, err
		}
		for _, row := range receipt.Sessions {
			if row.Sample.PID == s.PID {
				sample = row.Sample
			}
		}
	}
	return receipt, sample, nil
}

func (a *watchApp) applySessionAction(action watchSessionAction) bool {
	if action.Action != "park" && action.Action != "unpark" && action.Action != "rename" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	entry := a.tracker.entries[action.Sample.PID]
	if entry == nil || !watchSameClickSession(action.Sample, entry.Sample) || action.Sample.NamingAgentStarted != entry.Sample.NamingAgentStarted || action.Sample.WindowStarted != entry.Sample.WindowStarted {
		return false
	}
	if action.Action == "rename" {
		return a.queueSelfRename(entry.Sample, action)
	}
	park := action.Action == "park"
	if entry.Parked != park && a.toggleRowPark(action.Sample) != nil {
		return false
	}
	a.save()
	return true
}

func (a *watchApp) receiveSessionAction(lp uintptr) uintptr {
	if lp == 0 {
		return 0
	}
	data := (*watchCopyData)(unsafe.Pointer(lp))
	if data.Tag != watchSessionActionTag || data.Size == 0 || data.Size > 16384 || data.Data == 0 {
		return 0
	}
	var action watchSessionAction
	if json.Unmarshal(unsafe.Slice((*byte)(unsafe.Pointer(data.Data)), int(data.Size)), &action) != nil {
		return 0
	}
	if a.applySessionAction(action) {
		return 1
	}
	return 0
}

func cmdSessionAction(action string, args []string) error {
	p, err := parseArgs(args, "check")
	if err != nil {
		return err
	}
	if len(p.pos) != 1 {
		return fmt.Errorf("Use %s self|PID|unique-name [--check]", action)
	}
	dir, err := watchDirectory(p)
	if err != nil {
		return err
	}
	receipt, sample, err := watchActionTarget(dir, p.pos[0])
	if err != nil {
		return err
	}
	if p.has("check") {
		emit(map[string]any{"checked": true, "action": action, "pid": sample.PID, "name": firstNonEmpty(sample.Name, sample.Title), "tool": sample.Tool})
		return nil
	}
	if action == "shelve" {
		var selfRoot uint32
		if processes, err := snapshot(); err == nil {
			selfRoot = processes.selfRoot()
		}
		out, err := runCLIShelve(dir, p.pos[0], sample, selfRoot)
		if err != nil {
			return err
		}
		emit(out)
		return nil
	}
	if err := deliverSessionAction(receipt.PID, watchSessionAction{Action: action, Sample: sample}); err != nil {
		return err
	}
	emit(map[string]any{"action": action, "pid": sample.PID, "parked": action == "park"})
	return nil
}

func deliverSessionAction(watcherPID uint32, action watchSessionAction) error {
	var window uintptr
	class := windows.StringToUTF16Ptr("AgentsCLIWatchPanel")
	for {
		window, _, _ = watchUser.NewProc("FindWindowExW").Call(0, window, uintptr(unsafe.Pointer(class)), 0)
		if window == 0 {
			return errors.New("Matching watcher panel is unavailable")
		}
		if watchWindowPID(window) == watcherPID {
			break
		}
	}
	b, _ := json.Marshal(action)
	data := watchCopyData{Tag: watchSessionActionTag, Size: uint32(len(b)), Data: uintptr(unsafe.Pointer(&b[0]))}
	var result uintptr
	ok, _, _ := watchUser.NewProc("SendMessageTimeoutW").Call(window, 0x4a, 0, uintptr(unsafe.Pointer(&data)), 0x2|0x20, 2000, uintptr(unsafe.Pointer(&result)))
	runtime.KeepAlive(b)
	if ok == 0 || result != 1 {
		return errors.New("Watcher did not confirm the action; inspect its row before retrying")
	}
	return nil
}

// CLI shelving never opens modal MessageBox dialogs; non-self targets return
// structured success or error synchronously, while self detaches shelf save.
func runCLIShelve(dir, ref string, sample watchSample, selfRoot uint32) (map[string]any, error) {
	if sample.Tool != "claude" && sample.Tool != "codex" {
		return nil, fmt.Errorf("Verified shelving is not yet available for %s; window left open", sample.Tool)
	}
	if ref == "self" || (selfRoot != 0 && selfRoot == sample.PID) {
		entry, err := shelfResolve(sample)
		if err != nil {
			return nil, err
		}
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		cmd := watchBackgroundCommand(exe, []string{"shelf", "save", "--state-dir", dir}, nil)
		reader, writer, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		defer writer.Close()
		cmd.Stdin, cmd.Stdout, cmd.Stderr = reader, nil, nil
		if err = cmd.Start(); err != nil {
			reader.Close()
			return nil, err
		}
		reader.Close()
		_, err = writer.Write([]byte(shelfReviewJSON(sample)))
		writer.Close()
		cmd.Process.Release()
		if err != nil {
			return nil, err
		}
		return map[string]any{"shelving_requested": true, "pid": sample.PID, "id": entry.ID}, nil
	}
	if err := watchShelfAction(dir, "save", "", shelfReviewJSON(sample)); err != nil {
		return nil, err
	}
	return map[string]any{"shelved": true, "pid": sample.PID}, nil
}
