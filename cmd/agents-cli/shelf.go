//go:build windows

package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type shelfEntry struct {
	ID           string      `json:"id"`
	Name         string      `json:"name"`
	Tool         string      `json:"tool"`
	Conversation string      `json:"conversation,omitempty"`
	Directory    string      `json:"directory,omitempty"`
	Exe          string      `json:"exe,omitempty"`
	Args         []string    `json:"args,omitempty"`
	Env          []string    `json:"env,omitempty"`
	Saved        time.Time   `json:"saved"`
	State        string      `json:"state"`
	Problem      string      `json:"problem,omitempty"`
	Source       watchSample `json:"source"`
	ResumedPID   uint32      `json:"resumed_pid,omitempty"`
	ResumedStart string      `json:"resumed_start,omitempty"`
	WorkerPID    uint32      `json:"worker_pid,omitempty"`
	WorkerStart  string      `json:"worker_start,omitempty"`
}

func shelfPath(dir string) string { return filepath.Join(dir, "shelf.json") }

func (a *watchApp) refreshShelfPending() {
	entries, err := shelfReconciled(a.dir)
	if err != nil {
		return
	}
	pending := map[string]bool{}
	for _, e := range entries {
		if e.State == "pending" {
			pending[watchNameKey(e.Source)] = true
		}
	}
	a.shelfCount.Store(int64(len(watchShelfVisible(entries, ""))))
	a.shelfPending.Store(&pending)
	if owner := watchShelfOwner(); owner != 0 {
		watchUser.NewProc("InvalidateRect").Call(owner, 0, 1)
	}
}

func shelfRead(dir string) ([]shelfEntry, error) {
	f, err := os.Open(shelfPath(dir))
	if os.IsNotExist(err) {
		return []shelfEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 8*1024*1024+1))
	if err != nil {
		return nil, err
	}
	if len(b) > 8*1024*1024 {
		return nil, errors.New("Shelf exceeds its size limit; no entries changed")
	}
	var entries []shelfEntry
	if err = json.Unmarshal(b, &entries); err != nil {
		return nil, fmt.Errorf("Shelf is unreadable; no entries changed: %w", err)
	}
	return entries, nil
}

type shelfLiveKey struct{ tool, profile, conversation string }
type shelfLiveProcess struct {
	pid     uint32
	started string
}

func shelfIdentity(tool, profile, conversation string) shelfLiveKey {
	return shelfLiveKey{tool, profileKey(profile), strings.ToLower(conversation)}
}

func reconcileShelved(entries []shelfEntry, live map[shelfLiveKey]shelfLiveProcess) bool {
	return reconcileShelfStarts(entries, live, nil)
}

func reconcileShelfStarts(entries []shelfEntry, live map[shelfLiveKey]shelfLiveProcess, ready map[shelfLiveProcess]bool) bool {
	changed := false
	for i := range entries {
		e := &entries[i]
		if e.State == "starting" {
			if shelfAlive(e.ResumedPID, e.ResumedStart) {
				if ready[shelfLiveProcess{e.ResumedPID, e.ResumedStart}] {
					e.State, e.Problem = "resumed", ""
					changed = true
				}
				continue
			}
			e.State, e.Problem = "shelved", "Session exited during startup. Resume to try again."
			e.ResumedPID, e.ResumedStart = 0, ""
			changed = true
		}
		if e.State != "shelved" || e.Conversation == "" {
			continue
		}
		for _, setting := range e.Env {
			key, profile, ok := strings.Cut(setting, "=")
			if !ok || !(e.Tool == "codex" && key == "CODEX_HOME" || e.Tool == "claude" && key == "CLAUDE_CONFIG_DIR") {
				continue
			}
			if p, ok := live[shelfIdentity(e.Tool, profile, e.Conversation)]; ok && shelfAlive(p.pid, p.started) {
				e.State, e.ResumedPID, e.ResumedStart, e.Problem = "resumed", p.pid, p.started, ""
				changed = true
			}
		}
	}
	return changed
}

func shelfReconciled(dir string) ([]shelfEntry, error) {
	entries, err := shelfRead(dir)
	if err != nil || !slices.ContainsFunc(entries, func(e shelfEntry) bool { return e.State == "shelved" || e.State == "starting" }) {
		return entries, err
	}
	sessions, _, err := discover(discoverOpts{})
	if err != nil {
		return nil, err
	}
	live := make(map[shelfLiveKey]shelfLiveProcess)
	for _, s := range sessions {
		if s.AgentPID == 0 || !s.Alive {
			continue
		}
		var profile, conversation string
		switch s.Tool {
		case "codex":
			profile = s.Home
			conversation = firstNonEmpty(resumeThread(commandLine(s.AgentPID)), s.ThreadID, s.SessionID)
		case "claude":
			base, record, err := claudeSessionRecord(watchSample{Session: s})
			if err != nil {
				continue
			}
			profile, conversation = base, record.SessionID
		default:
			continue
		}
		if profile != "" && conversation != "" {
			live[shelfIdentity(s.Tool, profile, conversation)] = shelfLiveProcess{s.PID, startTime(s.PID).Format(time.RFC3339Nano)}
		}
	}
	ready := make(map[shelfLiveProcess]bool)
	for _, e := range entries {
		if e.State != "starting" || !shelfAlive(e.ResumedPID, e.ResumedStart) {
			continue
		}
		screen, err := peek(e.ResumedPID, 0)
		if err == nil && shelfComposerEmpty(e.Tool, screen) {
			ready[shelfLiveProcess{e.ResumedPID, e.ResumedStart}] = true
		}
	}
	if reconcileShelfStarts(entries, live, ready) {
		err = shelfUpdate(dir, func(current *[]shelfEntry) error {
			reconcileShelfStarts(*current, live, ready)
			entries = *current
			return nil
		})
	}
	return entries, err
}

// All writers, including pending requests and resume, serialize across processes.
func shelfUpdate(dir string, change func(*[]shelfEntry) error) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(shelfPath(dir)+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	var ov windows.Overlapped
	if err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &ov); err != nil {
		return err
	}
	defer windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ov)
	entries, err := shelfRead(dir)
	if err != nil {
		return err
	}
	if err = change(&entries); err != nil {
		return err
	}
	b, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	if len(b) > 8*1024*1024 {
		return errors.New("Shelf exceeds its size limit; session left open")
	}
	tmp, err := os.CreateTemp(dir, ".shelf-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(b); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return windows.MoveFileEx(windows.StringToUTF16Ptr(tmp.Name()), windows.StringToUTF16Ptr(shelfPath(dir)), windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func shelfSameSource(a, b watchSample) bool {
	return watchSameClickSession(a, b) && a.NamingAgentStarted == b.NamingAgentStarted
}
func shelfAlive(pid uint32, started string) bool {
	return pid != 0 && started != "" && isAlive(pid) && startTime(pid).Format(time.RFC3339Nano) == started
}
func shelfSourceAlive(e shelfEntry) bool { return shelfAlive(e.Source.PID, e.Source.RootStarted) }
func shelfID() string                    { var b [16]byte; _, _ = rand.Read(b[:]); return hex.EncodeToString(b[:]) }

func shelfSource(s watchSample) error {
	if p := watchTargetProblem(s, watchReadTarget(s)); p != "" {
		return errors.New(p)
	}
	if !shelfAlive(s.AgentPID, s.NamingAgentStarted) {
		return errors.New("Agent changed; reopen the menu")
	}
	if watchWindowTitle(s.HWND) != s.Title {
		return errors.New("Title changed; reopen the menu")
	}
	return nil
}

func shelfComposerEmpty(tool string, p *peekResult) bool {
	return p != nil && ((tool == "claude" && claudeRenameReady(p)) || watchRenameComposerEmpty(tool, p.Lines))
}

func shelfIdle(s watchSample, p *peekResult) bool {
	return shelfComposerEmpty(s.Tool, p) && s.WorkProcesses == 0 && !s.Working && (s.Agents.Running == nil || *s.Agents.Running == 0)
}

func shelfSend(s watchSample, text string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "_shelf-send", strconv.FormatUint(uint64(s.PID), 10), text)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.WaitDelay = 100 * time.Millisecond
	b, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("Command submission failed; inspect the session before retrying")
	}
	var receipt struct {
		Submitted *bool `json:"submitted"`
	}
	if json.Unmarshal(b, &receipt) != nil || receipt.Submitted == nil || !*receipt.Submitted {
		return errors.New("Submission uncertain; nothing resent. Inspect the session")
	}
	return nil
}

// cmdShelfSend delivers the shelf's own fixed commands after the owner has
// confirmed shelving in the watcher. send's agent-to-agent caller policy does
// not apply to this, so nothing but these commands is accepted.
func cmdShelfSend(args []string) (result error) {
	audit := startSendAudit("shelf")
	defer func() { audit.finish(result, false) }()
	if len(args) != 2 || (args[1] != "/exit" && args[1] != "/status") {
		return errors.New("usage: agents-cli _shelf-send PID /exit|/status")
	}
	audit.input(len(args[1]), true, false, "")
	s, procs, err := lookup(args[0])
	if err != nil {
		return err
	}
	audit.resolve(s, procs)
	if err := sendable(s); err != nil {
		return err
	}
	if err := selfSlashRefusal(s, "inject", args[1]); err != nil {
		return err
	}
	return deliverInject(audit, s, args[1], true, false)
}

var shelfUUID = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)

func shelfStatusPanel(lines []string) []string {
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	if end == 0 || !strings.Contains(lines[end-1], "←/→ tabs") || !strings.Contains(lines[end-1], "esc close") {
		return nil
	}
	for i := end - 2; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), ">_ Session status") {
			for j := i + 1; j < end; j++ {
				if strings.Join(strings.Fields(lines[j]), " ") == "Overview Configuration Session" {
					return lines[j+1 : end]
				}
			}
			break
		}
	}
	return nil
}

func shelfStatusID(lines []string) string {
	// Only a freshly requested native status panel supplies Codex identity.
	var ids []string
	for _, line := range lines {
		line = strings.TrimSpace(strings.Trim(line, "│┃| "))
		if strings.HasPrefix(strings.ToLower(line), "session:") {
			if id := shelfUUID.FindString(line); id != "" {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 1 {
		return ids[0]
	}
	return ""
}

func shelfWorkingDirectory(pid uint32) string {
	h, p, ok := processParams(pid)
	if !ok {
		return ""
	}
	defer windows.CloseHandle(h)
	u := p.CurrentDirectory.DosPath
	if u.Length == 0 || u.Buffer == nil {
		return ""
	}
	b := make([]uint16, u.Length/2)
	var n uintptr
	if windows.ReadProcessMemory(h, uintptr(unsafe.Pointer(u.Buffer)), (*byte)(unsafe.Pointer(&b[0])), uintptr(u.Length), &n) != nil {
		return ""
	}
	return windows.UTF16ToString(b)
}

func shelfResolve(s watchSample) (shelfEntry, error) {
	e := shelfEntry{ID: shelfID(), Name: firstNonEmpty(watchShortName(watchRowLabel(s)), s.Tool), Tool: s.Tool, Source: s, Saved: time.Now().UTC(), State: "saved"}
	if err := shelfSource(s); err != nil {
		return e, err
	}
	e.Directory = shelfWorkingDirectory(s.AgentPID)
	e.Exe = exePath(commandLine(s.AgentPID))
	if e.Directory == "" || e.Exe == "" {
		return e, errors.New("Could not verify executable and working folder; window left open")
	}
	switch s.Tool {
	case "claude":
		base, record, err := claudeSessionRecord(s)
		if err != nil {
			return e, err
		}
		e.Conversation = record.SessionID
		e.Directory = record.Cwd
		e.Args = []string{"--resume", e.Conversation}
		e.Env = append(e.Env, "CLAUDE_CONFIG_DIR="+base)
	case "codex":
		if s.Home == "" {
			return e, errors.New("Codex account/profile is unknown")
		}
		id := firstNonEmpty(resumeThread(commandLine(s.AgentPID)), s.ThreadID, s.SessionID)
		if s.Reason == "usage limit / quota" && id == "" {
			r, err := shelfQuotaTranscript(s)
			if err != nil {
				return e, err
			}
			id, e.Directory = r.Conversation, r.Directory
		}
		if id != "" && shelfUUID.FindString(id) == id {
			e.Conversation = id
			e.Args = []string{"resume", id}
			e.Env = append(e.Env, "CODEX_HOME="+s.Home)
			break
		}
		p, err := peek(s.PID, 0)
		if err != nil {
			return e, err
		}
		if shelfStatusPanel(p.Lines) == nil && !watchRenameComposerEmpty(s.Tool, p.Lines) {
			if err := keyFor(s.PID, s.Tool, "escape"); err != nil {
				return e, err
			}
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				time.Sleep(100 * time.Millisecond)
				p, err = peek(s.PID, 0)
				if err != nil {
					return e, err
				}
				if watchRenameComposerEmpty(s.Tool, p.Lines) {
					break
				}
			}
			if !watchRenameComposerEmpty(s.Tool, p.Lines) {
				return e, errors.New("Could not identify the Codex conversation safely; session left open")
			}
		}
		before := strings.Join(p.Lines, "\n")
		var sendErr error
		if shelfStatusPanel(p.Lines) == nil {
			sendErr = shelfSend(s, "/status")
		}
		moves := 0
		lastPanel := ""
		until := time.Now().Add(3 * time.Second)
		for time.Now().Before(until) {
			time.Sleep(150 * time.Millisecond)
			p, err = peek(s.PID, 0)
			if err != nil {
				return e, err
			}
			if panel := shelfStatusPanel(p.Lines); panel != nil {
				e.Conversation = shelfStatusID(panel)
				if e.Conversation != "" {
					break
				}
				if content := strings.Join(panel, "\n"); moves < 3 && content != lastPanel {
					if err = shelfSource(s); err != nil {
						return e, err
					}
					if err = keyFor(s.PID, s.Tool, "right"); err != nil {
						return e, err
					}
					lastPanel = content
					moves++
				}
			} else if sendErr == nil && strings.Join(p.Lines, "\n") != before {
				e.Conversation = shelfStatusID(p.Lines)
				if e.Conversation != "" {
					break
				}
			}
		}
		if e.Conversation == "" {
			if sendErr != nil {
				return e, sendErr
			}
			return e, errors.New("Could not verify the current Codex session from /status; window left open")
		}
		// /status is a native information panel, never an agent prompt.
		if !watchRenameComposerEmpty(s.Tool, p.Lines) {
			if err = keyFor(s.PID, s.Tool, "escape"); err != nil {
				return e, err
			}
			time.Sleep(150 * time.Millisecond)
		}
		e.Args = []string{"resume", e.Conversation}
		e.Env = append(e.Env, "CODEX_HOME="+s.Home)
	default:
		return e, fmt.Errorf("Verified shelving is not yet available for %s; window left open", s.Tool)
	}
	// Preserve explicit launch permissions/model options, never arbitrary argv or secrets.
	args, _ := windows.DecomposeCommandLine(commandLine(s.AgentPID))
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--dangerously-skip-permissions", "--dangerously-bypass-approvals-and-sandbox", "--no-daemon", "--no-alt-screen":
			e.Args = append(e.Args, args[i])
		case "--permission-mode", "--model", "--sandbox", "--ask-for-approval", "--profile":
			if i+1 < len(args) {
				e.Args = append(e.Args, args[i], args[i+1])
				i++
			}
		}
	}
	if info, err := os.Stat(e.Directory); err != nil || !info.IsDir() {
		return e, errors.New("Working folder is unavailable; window left open")
	}
	key := sha256.Sum256([]byte(e.Tool + "\x00" + strings.ToLower(strings.Join(e.Env, "\x00")) + "\x00" + strings.ToLower(e.Conversation)))
	e.ID = hex.EncodeToString(key[:16])
	return e, shelfSource(s)
}

func shelfStore(dir string, e shelfEntry) error {
	return shelfUpdate(dir, func(entries *[]shelfEntry) error {
		for i, old := range *entries {
			if old.ID == e.ID && e.Conversation != "" {
				if old.State == "closing" || old.State == "preparing" || old.State == "pending" {
					return errors.New("Shelving is already in progress")
				}
				if (shelfSourceAlive(old) && !shelfSameSource(old.Source, e.Source)) || (shelfAlive(old.ResumedPID, old.ResumedStart) && old.ResumedPID != e.Source.PID) {
					return errors.New("This conversation is already open elsewhere")
				}
				(*entries)[i] = e
				return nil
			}
			if shelfSameSource(old.Source, e.Source) && old.State != "preparing" && old.State != "cancelled" && old.State != "completed" && old.State != "failed" {
				return errors.New("Shelving is already pending")
			}
		}
		*entries = append(*entries, e)
		return nil
	})
}

func shelfChange(dir, id string, change func(*shelfEntry) error) error {
	return shelfUpdate(dir, func(entries *[]shelfEntry) error {
		for i := range *entries {
			if (*entries)[i].ID == id {
				return change(&(*entries)[i])
			}
		}
		return errors.New("Shelf entry no longer exists")
	})
}

func shelfClose(e shelfEntry) error {
	s := e.Source
	if err := shelfSource(s); err != nil {
		return err
	}
	// Pin the verified agent process across the graceful-exit attempt.
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, s.AgentPID)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if err := shelfSource(s); err != nil {
		return err
	}
	wrappers := map[uint32]bool{}
	if pre, err := snapshot(); err == nil {
		for cur := pre[s.AgentPID]; cur != nil && cur.PPID != 0 && cur.PPID != s.PID; cur = pre[cur.PPID] {
			if wrappers[cur.PPID] {
				break
			}
			wrappers[cur.PPID] = true
		}
	}
	var grace uint32
	if p, err := peek(s.PID, 0); err == nil && shelfIdle(s, p) {
		// Exit can destroy the composer before the sender sees its receipt.
		_ = shelfSend(s, "/exit")
		grace = 5000
	}
	state, err := windows.WaitForSingleObject(h, grace)
	if err != nil {
		return err
	}
	if state == uint32(windows.WAIT_TIMEOUT) {
		if err := windows.TerminateProcess(h, 1); err != nil {
			if state, _ := windows.WaitForSingleObject(h, 0); state != windows.WAIT_OBJECT_0 {
				return err
			}
		}
		if state, err := windows.WaitForSingleObject(h, 2000); err != nil || state != windows.WAIT_OBJECT_0 {
			return errors.New("Saved successfully; agent exit could not be verified")
		}
	}
	if !shelfSourceAlive(e) {
		return nil
	}
	return shelfCloseHost(e, wrappers)
}

func shelfCloseHost(e shelfEntry, wrappers map[uint32]bool) error {
	s := e.Source
	// A /k host shell (and a launcher batch script's trailing cmd /k) may
	// survive the agent. Exit each verified empty cmd prompt in turn; never
	// close the shared Windows Terminal HWND.
	for round := 0; round < 2 && shelfSourceAlive(e); round++ {
		var activePID uint32
		var settleErr error
		deadline := time.Now().Add(2 * time.Second)
		for {
			if !shelfSourceAlive(e) {
				return nil
			}
			m, err := snapshot()
			if err != nil {
				return err
			}
			if !shelfSourceAlive(e) {
				return nil
			}
			var fatal error
			activePID, settleErr, fatal = shelfActiveHostShell(m, s.PID, s.AgentPID, wrappers)
			if fatal != nil {
				return fatal
			}
			if settleErr == nil {
				shell, err := peek(s.PID, 0)
				if !shelfSourceAlive(e) {
					return nil
				}
				if err != nil {
					settleErr = err
				} else if !shelfPromptEmpty(shell, shelfWorkingDirectory(activePID)) {
					settleErr = errors.New("Saved successfully; host prompt is not empty or could not be verified, so it was left open")
				} else {
					m2, err := snapshot()
					if err != nil {
						return err
					}
					if !shelfSourceAlive(e) {
						return nil
					}
					active2, settle2, fatal2 := shelfActiveHostShell(m2, s.PID, s.AgentPID, wrappers)
					if fatal2 != nil {
						return fatal2
					}
					if settle2 == nil && active2 == activePID {
						settleErr = nil
						break
					}
				}
			}
			if !time.Now().Before(deadline) {
				return settleErr
			}
			time.Sleep(50 * time.Millisecond)
		}
		activeStart := startTime(activePID).Format(time.RFC3339Nano)
		if err := inject(s.PID, "exit", true); err != nil {
			return err
		}
		until := time.Now().Add(2 * time.Second)
		for shelfSourceAlive(e) && shelfAlive(activePID, activeStart) && time.Now().Before(until) {
			time.Sleep(50 * time.Millisecond)
		}
		if shelfSourceAlive(e) && shelfAlive(activePID, activeStart) {
			return errors.New("Saved successfully; host shell remains open")
		}
	}
	if shelfSourceAlive(e) {
		return errors.New("Saved successfully; host shell remains open")
	}
	return nil
}

func shelfActiveHostShell(m procMap, hostPID, agentPID uint32, wrappers map[uint32]bool) (uint32, error, error) {
	if m[hostPID] == nil || !strings.EqualFold(m[hostPID].Name, "cmd.exe") {
		return 0, nil, errors.New("Agent exited; remaining host is not a verified cmd shell")
	}
	var keepalive uint32
	for _, pid := range m.descendants(hostPID) {
		p := m[pid]
		if pid == agentPID || p == nil || strings.EqualFold(p.Name, "conhost.exe") || strings.EqualFold(p.Name, "openconsole.exe") || !isAlive(pid) {
			continue
		}
		if wrappers[pid] {
			return 0, fmt.Errorf("Agent exited; host still has a running child (%s, PID %d), so it was left open", p.Name, pid), nil
		}
		if keepalive == 0 && p.PPID == hostPID && strings.EqualFold(p.Name, "cmd.exe") && shelfKeepaliveCmd(commandLine(pid)) {
			keepalive = pid
			continue
		}
		return 0, nil, fmt.Errorf("Agent exited; host still has a running child (%s, PID %d), so it was left open", p.Name, pid)
	}
	if keepalive != 0 {
		return keepalive, nil, nil
	}
	return hostPID, nil, nil
}

func shelfKeepaliveCmd(cmdline string) bool {
	args, err := windows.DecomposeCommandLine(cmdline)
	if err != nil || len(args) == 0 {
		return false
	}
	base := strings.ToLower(filepath.Base(args[0]))
	if base != "cmd.exe" && base != "cmd" {
		return false
	}
	for _, arg := range args[1:] {
		if !strings.EqualFold(arg, "/k") && !strings.EqualFold(arg, "/d") {
			return false
		}
	}
	return true
}

func shelfPromptEmpty(p *peekResult, cwd string) bool {
	if p == nil || cwd == "" {
		return false
	}
	if p.CursorRow <= 0 {
		return shelfShellEmpty(p.Lines, cwd)
	}
	want := filepath.Clean(cwd) + ">"
	if strings.EqualFold(p.CursorPrefix, want) {
		return true
	}
	if p.Width > 0 && len(want) > p.Width {
		joined := p.CursorPrefix
		for row := p.CursorRow - 2; row >= 0 && len(joined) < len(want); row-- {
			joined = p.Lines[row] + joined
			if strings.EqualFold(joined, want) {
				return true
			}
		}
	}
	return false
}

func shelfShellEmpty(lines []string, cwd string) bool {
	if cwd == "" {
		return false
	}
	tail := trimBlankTail(lines)
	if len(tail) == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(tail[len(tail)-1]), filepath.Clean(cwd)+">")
}

func shelfSaveClose(dir string, s watchSample) error {
	e, err := shelfResolve(s)
	if err != nil {
		return err
	}
	return shelfSaveResolved(dir, e, shelfClose)
}

func shelfSaveResolved(dir string, e shelfEntry, closeSession func(shelfEntry) error) error {
	e.State = "closing"
	if err := shelfStore(dir, e); err != nil {
		return err
	} // durable save must succeed before /exit
	err := closeSession(e)
	writeErr := shelfChange(dir, e.ID, func(saved *shelfEntry) error {
		saved.State = "shelved"
		if err != nil {
			saved.State = "window-open"
			saved.Problem = err.Error()
		}
		return nil
	})
	if err != nil {
		return err
	}
	return writeErr
}

func shelfQueue(dir string, s watchSample) error {
	if s.Tool != "claude" && s.Tool != "codex" {
		return fmt.Errorf("Verified shelving is not yet available for %s", s.Tool)
	}
	if err := shelfSource(s); err != nil {
		return err
	}
	return shelfStore(dir, shelfEntry{ID: shelfID(), Name: firstNonEmpty(watchShortName(watchRowLabel(s)), s.Tool), Tool: s.Tool, Source: s, Saved: time.Now().UTC(), State: "pending"})
}

func shelfTick(dir string) error {
	entries, err := shelfRead(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.State == "preparing" && !shelfAlive(entry.WorkerPID, entry.WorkerStart) {
			return shelfChange(dir, entry.ID, func(e *shelfEntry) error {
				e.State = "pending"
				for _, saved := range entries {
					if saved.Conversation != "" && shelfSameSource(saved.Source, e.Source) {
						e.State = "completed"
						break
					}
				}
				return nil
			})
		}
		if entry.State != "pending" {
			continue
		}
		s := entry.Source
		if !shelfSourceAlive(entry) || !shelfAlive(s.AgentPID, s.NamingAgentStarted) {
			return shelfChange(dir, entry.ID, func(e *shelfEntry) error {
				e.State = "failed"
				e.Problem = "Original session ended or changed before shelving"
				return nil
			})
		}
		b, readErr := os.ReadFile(filepath.Join(dir, "status.json"))
		var receipt watchReceipt
		if readErr != nil || json.Unmarshal(b, &receipt) != nil || time.Since(receipt.Updated) > 5*time.Second {
			continue
		}
		found := false
		for _, live := range receipt.Sessions {
			if shelfSameSource(live.Sample, s) {
				s = live.Sample
				found = true
				break
			}
		}
		if !found {
			continue
		}
		p, err := peek(s.PID, 0)
		if err != nil || !shelfIdle(s, p) {
			continue
		}
		// Claim once under the store lock before doing external work.
		if err = shelfChange(dir, entry.ID, func(e *shelfEntry) error {
			if e.State != "pending" {
				return errors.New("Request changed")
			}
			e.State = "preparing"
			e.WorkerPID = uint32(os.Getpid())
			e.WorkerStart = startTime(e.WorkerPID).Format(time.RFC3339Nano)
			return nil
		}); err != nil {
			return err
		}
		err = shelfSaveClose(dir, s)
		return shelfChange(dir, entry.ID, func(e *shelfEntry) error {
			e.State = "completed"
			if err != nil {
				e.State = "failed"
				e.Problem = err.Error()
			}
			return nil
		})
	}
	return nil
}

func shelfResume(dir, id string) error {
	// Keep the lock through spawn and PID recording to prevent double launch.
	return shelfChange(dir, id, func(e *shelfEntry) error {
		if e.Conversation == "" || e.State == "pending" || e.State == "preparing" || (e.State == "closing" && shelfSourceAlive(*e)) {
			return errors.New("This entry is not ready to resume")
		}
		if shelfAlive(e.ResumedPID, e.ResumedStart) {
			return errShelfResumed
		}
		if shelfSourceAlive(*e) {
			return errors.New("Session is already open; no duplicate was started")
		}
		if e.Tool != "claude" && e.Tool != "codex" && e.Tool != "vibe" {
			return errors.New("Unsupported resume provider")
		}
		// Recover an earlier spawn if saving its PID failed or the helper died.
		// Only our marker on the exact saved executable can suppress a new launch.
		processes, err := snapshot()
		if err != nil {
			return err
		}
		checked := 0
		for _, p := range processes {
			if strings.EqualFold(p.Name, filepath.Base(e.Exe)) {
				checked++
				if checked > 64 {
					return errors.New("Too many matching processes to verify duplicate protection")
				}
				if envVar(p.PID, "AGENTS_CLI_SHELF_ID") == e.ID {
					args, parseErr := windows.DecomposeCommandLine(commandLine(p.PID))
					if parseErr != nil || len(args) == 0 || !slices.Equal(args[1:], e.Args) {
						continue
					} // inherited markers on daemons/subagents do not identify this TUI
					e.ResumedPID = p.PID
					e.ResumedStart = startTime(p.PID).Format(time.RFC3339Nano)
					e.State = "starting"
					return nil
				}
			}
		}
		cmd := exec.Command(e.Exe, e.Args...)
		cmd.Dir = e.Directory
		cmd.Env = os.Environ()
		// Agent tool shells commonly export TERM=dumb for captured output.
		// A fresh interactive console must not inherit that non-TUI setting.
		for i := len(cmd.Env) - 1; i >= 0; i-- {
			if key, value, ok := strings.Cut(cmd.Env[i], "="); ok && strings.EqualFold(key, "TERM") && (value == "" || strings.EqualFold(value, "dumb")) {
				cmd.Env = append(cmd.Env[:i], cmd.Env[i+1:]...)
			}
		}
		for _, v := range e.Env {
			key, _, ok := strings.Cut(v, "=")
			if !ok || (key != "CODEX_HOME" && key != "CLAUDE_CONFIG_DIR" && !(key == "VIBE_HOME" && e.Tool == "vibe")) {
				return errors.New("Invalid saved profile")
			}
			for i := len(cmd.Env) - 1; i >= 0; i-- {
				if strings.HasPrefix(strings.ToUpper(cmd.Env[i]), key+"=") {
					cmd.Env = append(cmd.Env[:i], cmd.Env[i+1:]...)
				}
			}
			cmd.Env = append(cmd.Env, v)
		}
		for i := len(cmd.Env) - 1; i >= 0; i-- {
			if strings.HasPrefix(strings.ToUpper(cmd.Env[i]), "AGENTS_CLI_SHELF_ID=") {
				cmd.Env = append(cmd.Env[:i], cmd.Env[i+1:]...)
			}
		}
		cmd.Env = append(cmd.Env, "AGENTS_CLI_SHELF_ID="+e.ID)
		pid, err := shelfStartConsole(cmd.Path, cmd.Args, cmd.Dir, cmd.Env)
		if err != nil {
			return err
		}
		e.ResumedPID = pid
		e.ResumedStart = startTime(e.ResumedPID).Format(time.RFC3339Nano)
		e.State = "starting"
		e.Problem = ""
		return nil
	})
}

// Do not use os/exec.Start here: its redirected standard handles replace the
// new console's input with NUL, causing real TUIs to exit or remain invisible.
func shelfStartConsole(exe string, args []string, dir string, env []string) (uint32, error) {
	application, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return 0, err
	}
	command, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		return 0, err
	}
	cwd, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	slices.SortFunc(env, func(a, b string) int { return strings.Compare(strings.ToUpper(a), strings.ToUpper(b)) })
	// Build the double-terminated block entry by entry, rejecting embedded NULs.
	var environment []uint16
	for _, value := range env {
		encoded, err := windows.UTF16FromString(value)
		if err != nil {
			return 0, err
		}
		environment = append(environment, encoded...)
	}
	environment = append(environment, 0, 0)
	startup := windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfo{})), Flags: windows.STARTF_USESHOWWINDOW, ShowWindow: windows.SW_SHOWNOACTIVATE}
	var process windows.ProcessInformation
	if err := windows.CreateProcess(application, command, nil, nil, false, windows.CREATE_NEW_CONSOLE|windows.CREATE_UNICODE_ENVIRONMENT, &environment[0], cwd, &startup, &process); err != nil {
		return 0, err
	}
	windows.CloseHandle(process.Thread)
	windows.CloseHandle(process.Process)
	return process.ProcessId, nil
}

func cmdShelf(args []string) error {
	p, err := parseArgs(args, "all")
	if err != nil {
		return err
	}
	dir, err := watchDirectory(p)
	if err != nil {
		return err
	}
	if len(p.pos) == 0 {
		return errors.New("Use shelf list|ui|tick|resume ID|cancel ID")
	}
	switch p.pos[0] {
	case "list":
		entries, err := shelfReconciled(dir)
		if err != nil {
			return err
		}
		if !p.boolean("all") {
			entries = watchShelfVisible(entries, "")
		}
		emit(entries)
		return nil
	case "tick":
		return shelfTick(dir)
	case "resume-with":
		if len(p.pos) != 3 {
			return errors.New("Use shelf resume-with ID claude|codex")
		}
		return shelfResumeWith(dir, p.pos[1], p.pos[2])
	case "retry":
		if len(p.pos) != 2 {
			return errors.New("Use shelf retry ID")
		}
		var closeErr error
		err := shelfChange(dir, p.pos[1], func(e *shelfEntry) error {
			if e.State != "window-open" || e.Conversation == "" || e.Source.RootStarted == "" || e.Source.AgentPID == 0 {
				return errors.New("Only a verified saved session with an open host can be retried")
			}
			if isAlive(e.Source.AgentPID) {
				return errors.New("Original agent PID is still in use; host left open")
			}
			closeErr = shelfCloseHost(*e, nil)
			if closeErr != nil {
				e.Problem = closeErr.Error()
			} else {
				e.State, e.Problem = "shelved", ""
			}
			return nil
		})
		if err != nil {
			return err
		}
		return closeErr
	case "resume":
		if len(p.pos) != 2 {
			return errors.New("Use shelf resume ID")
		}
		if _, err := shelfReconciled(dir); err != nil {
			return err
		}
		return shelfResumeAndPresent(dir, p.pos[1])
	case "remove", "clear":
		if len(p.pos) != 2 {
			return errors.New("Use shelf remove ID")
		}
		return shelfUpdate(dir, func(entries *[]shelfEntry) error {
			for i, entry := range *entries {
				if entry.ID != p.pos[1] {
					continue
				}
				if entry.State == "preparing" || (entry.State == "closing" && shelfSourceAlive(entry)) {
					return errors.New("Shelving is still in progress")
				}
				*entries = slices.Delete(*entries, i, i+1)
				return nil
			}
			return errors.New("Shelf entry no longer exists")
		})
	case "cancel":
		if len(p.pos) != 2 {
			return errors.New("Use shelf cancel ID")
		}
		return shelfChange(dir, p.pos[1], func(e *shelfEntry) error {
			if e.State != "pending" {
				return errors.New("Only pending shelving can be cancelled")
			}
			e.State = "cancelled"
			return nil
		})
	case "ui":
		return watchShelfWindow(dir)
	case "review":
		var s watchSample
		if err = json.NewDecoder(io.LimitReader(os.Stdin, 16384)).Decode(&s); err != nil {
			return err
		}
		return watchShelfReview(dir, s)
	case "inspect":
		var s watchSample
		if err = json.NewDecoder(io.LimitReader(os.Stdin, 16384)).Decode(&s); err != nil {
			return err
		}
		entry, err := shelfResolve(s)
		if err != nil {
			return err
		}
		emit(entry)
		return nil
	case "save", "queue":
		var s watchSample
		if err = json.NewDecoder(io.LimitReader(os.Stdin, 16384)).Decode(&s); err != nil {
			return err
		}
		if p.pos[0] == "queue" {
			return shelfQueue(dir, s)
		}
		return shelfSaveClose(dir, s)
	case "cancel-source":
		var s watchSample
		if err = json.NewDecoder(io.LimitReader(os.Stdin, 16384)).Decode(&s); err != nil {
			return err
		}
		return shelfUpdate(dir, func(entries *[]shelfEntry) error {
			for i := range *entries {
				e := &(*entries)[i]
				if (e.State == "preparing" || e.State == "closing") && shelfSameSource(e.Source, s) {
					return errors.New("Shelving has already started; the saved entry will remain in Shelf")
				}
				if e.State == "pending" && shelfSameSource(e.Source, s) {
					e.State = "cancelled"
				}
			}
			return nil
		})
	}
	return errors.New("Unknown shelf command")
}

type claudePIDRecord struct {
	SessionID string `json:"sessionId"`
	ProcStart string `json:"procStart"`
	Cwd       string `json:"cwd"`
}

func claudeSessionRecord(s watchSample) (string, claudePIDRecord, error) {
	base := envVar(s.AgentPID, "CLAUDE_CONFIG_DIR")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".claude")
	}
	b, err := os.ReadFile(filepath.Join(base, "sessions", fmt.Sprint(s.AgentPID)+".json"))
	if err != nil {
		return "", claudePIDRecord{}, errors.New("Claude has no current PID/session record")
	}
	var record claudePIDRecord

	if json.Unmarshal(b, &record) != nil || shelfUUID.FindString(record.SessionID) != record.SessionID || len(record.SessionID) != 36 || record.ProcStart != strconv.FormatInt(startTime(s.AgentPID).UnixNano()/100+116444736000000000, 10) {
		return "", claudePIDRecord{}, errors.New("Claude session record is stale")
	}
	return base, record, nil
}
