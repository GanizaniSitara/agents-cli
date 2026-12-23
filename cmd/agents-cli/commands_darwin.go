package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

func lookupSession(ref string) (*macSession, error) {
	return resolveSession(ref, discoverSessions(liveDiscoverInput(), true, "", false))
}

func cmdLs(args []string) error {
	p, err := parseArgs(args, "all", "fast")
	if err != nil {
		return err
	}
	if len(p.pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(p.pos, " "))
	}
	sessions := discoverSessions(liveDiscoverInput(), p.boolean("fast"), p.str("tool", ""), p.boolean("all"))
	if sessions == nil {
		sessions = []macSession{}
	}
	emit(map[string]interface{}{"count": len(sessions), "sessions": sessions})
	return nil
}

func cmdTail(args []string) error {
	p, err := parseArgs(args, "history")
	if err != nil {
		return err
	}
	if len(p.pos) != 1 {
		return errors.New("usage: agents-cli tail <ref> [--lines N] [--above N]")
	}
	count, err := p.intFlag("lines", 40)
	if err != nil {
		return err
	}
	above, err := p.intFlag("above", 0)
	if err != nil {
		return err
	}
	if count <= 0 || above < 0 {
		return errors.New("--lines must be positive and --above nonnegative")
	}
	s, err := lookupSession(p.pos[0])
	if err != nil {
		return err
	}
	lines := readSessionText(s, above > 0 || p.boolean("history"), count+above)
	if above > 0 && len(lines) > above {
		lines = lines[:len(lines)-above]
	}
	if len(lines) > count {
		lines = lines[len(lines)-count:]
	}
	out := map[string]interface{}{
		"pid": s.PID, "agent_pid": s.AgentPID, "tool": s.Tool, "kind": s.backend(), "tty": s.TTY,
		"title": firstNonEmpty(s.Title, s.Name, s.Task), "lines": lines,
		"state": inferScreenState(lines, hasActiveWorkChildren(s.AgentPID, snapshotProcs())),
	}
	if s.WindowID != nil {
		out["window_id"] = *s.WindowID
	}
	if s.TmuxTarget != "" {
		out["tmux_target"] = s.TmuxTarget
	}
	emit(out)
	return nil
}

// ---- send / key ----------------------------------------------------------------

const (
	submitEchoTimeout   = 2 * time.Second
	submitEchoPoll      = 80 * time.Millisecond
	submitFallbackDelay = 150 * time.Millisecond
)

type sendDeps struct {
	doScript    func(tty string, windowID *int, payload string) error
	tmuxLiteral func(target, text string) error
	tmuxKey     func(target, key string) error
	read        func() []string
	sleep       func(time.Duration)
	now         func() time.Time
}

func liveSendDeps(s *macSession) sendDeps {
	return sendDeps{doScript: terminalDoScript, tmuxLiteral: tmuxSendLiteral, tmuxKey: tmuxSendKey,
		read: func() []string { return readSessionText(s, false, 80) }, sleep: time.Sleep, now: time.Now}
}

// echoNeedle is the tail of the first line of text, whitespace-collapsed, so
// a wrapped or re-rendered composer still matches.
func echoNeedle(text string) string {
	first := strings.SplitN(strings.TrimSpace(text), "\n", 2)[0]
	collapsed := []rune(strings.Join(strings.Fields(first), " "))
	if len(collapsed) > 24 {
		collapsed = collapsed[len(collapsed)-24:]
	}
	return string(collapsed)
}

func waitForEcho(text string, d sendDeps) bool {
	needle := echoNeedle(text)
	if needle == "" {
		return false
	}
	deadline := d.now().Add(submitEchoTimeout)
	for d.now().Before(deadline) {
		if strings.Contains(strings.Join(strings.Fields(strings.Join(d.read(), " ")), " "), needle) {
			return true
		}
		d.sleep(submitEchoPoll)
	}
	return false
}

// sendToSession types text, waits until the screen echoes it, then presses
// Enter as a separate write: TUIs such as Codex coalesce text and a trailing
// newline delivered together into one pasted block that never submits.
func sendToSession(s *macSession, text string, enter bool, d sendDeps) (echoed bool, backend string, err error) {
	typeText := func(t string) error { return d.doScript(s.TTY, s.WindowID, t) }
	pressEnter := func() error { return d.doScript(s.TTY, s.WindowID, "") }
	backend = "terminal"
	if s.TmuxTarget != "" {
		typeText = func(t string) error { return d.tmuxLiteral(s.TmuxTarget, t) }
		pressEnter = func() error { return d.tmuxKey(s.TmuxTarget, "enter") }
		backend = "tmux"
	} else if !enter {
		return false, backend, errTerminalNeedsEnter
	}
	if text != "" {
		if err := typeText(text); err != nil {
			return false, backend, err
		}
		if enter {
			if echoed = waitForEcho(text, d); !echoed {
				d.sleep(submitFallbackDelay)
			}
		}
	}
	if enter {
		if err := pressEnter(); err != nil {
			return echoed, backend, err
		}
	}
	return echoed, backend, nil
}

func cmdSend(args []string) error {
	p, err := parseArgs(args, "stdin", "no-enter", "force", "allow-argv")
	if err != nil {
		return err
	}
	if len(p.pos) < 1 {
		return errors.New(`usage: agents-cli send <ref> ("text" | --stdin) [--no-enter]`)
	}
	if via := p.str("via", "auto"); via != "auto" && via != "inject" {
		return fmt.Errorf("--via %s is not supported on macOS; use inject", via)
	}
	var text string
	switch {
	case p.boolean("stdin"):
		if len(p.pos) != 1 {
			return errors.New("--stdin cannot be combined with positional message text")
		}
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			return errors.New("cannot read message from stdin")
		}
		text = strings.TrimSuffix(string(raw), "\n")
	case len(p.pos) >= 2:
		text = strings.Join(p.pos[1:], " ")
	default:
		return errors.New("send needs message text or --stdin")
	}
	enter := !p.boolean("no-enter")
	s, err := lookupSession(p.pos[0])
	if err != nil {
		return err
	}
	if s.Self && !p.boolean("force") {
		return errors.New("refusing to send to the calling session without --force")
	}
	echoed, backend, err := sendToSession(s, text, enter, liveSendDeps(s))
	appendJSONL(stateDir(), "sends.jsonl", map[string]interface{}{
		"timestamp": nowISO(), "kind": "send", "backend": backend, "pid": s.PID, "agent_pid": s.AgentPID,
		"tool": s.Tool, "tty": s.TTY, "chars": len([]rune(text)), "enter": enter, "echoed": echoed, "ok": err == nil,
	})
	if err != nil {
		return err
	}
	emit(map[string]interface{}{"ok": true, "backend": backend, "pid": s.PID, "agent_pid": s.AgentPID,
		"tool": s.Tool, "tty": s.TTY, "enter": enter, "echoed": echoed})
	return nil
}

func cmdKey(args []string) error {
	p, err := parseArgs(args, "force")
	if err != nil {
		return err
	}
	if len(p.pos) != 2 {
		return errors.New("usage: agents-cli key <ref> enter|escape|ctrl-c|ctrl-u|tab|up|down|backspace")
	}
	key := strings.ToLower(p.pos[1])
	if _, ok := tmuxKeys[key]; !ok {
		return fmt.Errorf("unsupported key: %s", p.pos[1])
	}
	s, err := lookupSession(p.pos[0])
	if err != nil {
		return err
	}
	if s.Self && !p.boolean("force") {
		return errors.New("refusing to send a key to the calling session without --force")
	}
	backend := "terminal"
	if s.TmuxTarget != "" {
		backend = "tmux"
		err = tmuxSendKey(s.TmuxTarget, key)
	} else if tmuxKeys[key] == "Enter" {
		err = terminalDoScript(s.TTY, s.WindowID, "")
	} else {
		return errTerminalNeedsEnter
	}
	appendJSONL(stateDir(), "sends.jsonl", map[string]interface{}{
		"timestamp": nowISO(), "kind": "key", "backend": backend, "pid": s.PID, "agent_pid": s.AgentPID,
		"tool": s.Tool, "tty": s.TTY, "key": key, "ok": err == nil,
	})
	if err != nil {
		return err
	}
	emit(map[string]interface{}{"ok": true, "backend": backend, "pid": s.PID, "tool": s.Tool, "tty": s.TTY, "key": key})
	return nil
}

// ---- wait ------------------------------------------------------------------------

type waitDeps struct {
	read  func() []string
	alive func(int) bool
	procs func() []rawProc
	sleep func(time.Duration)
	now   func() time.Time
}

func lastLines(lines []string, n int) []string {
	if lines == nil {
		return []string{}
	}
	if len(lines) > n {
		return lines[len(lines)-n:]
	}
	return lines
}

// waitForSession polls until the agent exits, the screen matches, or the
// screen stays unchanged in the idle state for idleFor. Exit code 124 on timeout.
func waitForSession(s *macSession, idleFor, timeout, poll time.Duration, match *regexp.Regexp, d waitDeps) (int, map[string]interface{}) {
	start := d.now()
	deadline := start.Add(timeout)
	var last []string
	var quietSince time.Time
	base := func(status string, now time.Time, lines []string) map[string]interface{} {
		return map[string]interface{}{"status": status, "pid": s.PID, "agent_pid": s.AgentPID, "tool": s.Tool,
			"elapsed_seconds": now.Sub(start).Round(10 * time.Millisecond).Seconds(), "lines": lastLines(lines, 20)}
	}
	for {
		now := d.now()
		if !d.alive(s.AgentPID) {
			return 0, base("exited", now, last)
		}
		lines := []string{}
		if s.TTY != "" {
			lines = d.read()
		}
		if match != nil && match.MatchString(strings.Join(lines, "\n")) {
			out := base("matched", now, lines)
			out["match"] = match.String()
			return 0, out
		}
		state := inferScreenState(lines, hasActiveWorkChildren(s.AgentPID, d.procs()))
		same := last != nil && strings.Join(lines, "\n") == strings.Join(last, "\n")
		if state == "idle" && (same || last == nil) {
			if quietSince.IsZero() {
				quietSince = now
			} else if now.Sub(quietSince) >= idleFor {
				out := base("idle", now, lines)
				out["idle_seconds"] = now.Sub(quietSince).Round(10 * time.Millisecond).Seconds()
				return 0, out
			}
		} else {
			quietSince = time.Time{}
		}
		last = lines
		if !now.Before(deadline) {
			out := base("timeout", now, lines)
			out["state"] = state
			return 124, out
		}
		d.sleep(min(poll, max(50*time.Millisecond, deadline.Sub(now))))
	}
}

func cmdWait(args []string) error {
	p, err := parseArgs(args)
	if err != nil {
		return err
	}
	if len(p.pos) != 1 {
		return errors.New("usage: agents-cli wait <ref> [--idle-for 10s] [--timeout 10m] [--match REGEX]")
	}
	idleFor, err := p.durationFlag("idle-for", 10*time.Second)
	if err != nil {
		return err
	}
	timeout, err := p.durationFlag("timeout", 10*time.Minute)
	if err != nil {
		return err
	}
	poll, err := p.durationFlag("poll", time.Second)
	if err != nil {
		return err
	}
	if timeout <= 0 || idleFor < 0 {
		return errors.New("--timeout must be positive and --idle-for nonnegative")
	}
	var match *regexp.Regexp
	if m := p.str("match", ""); m != "" {
		if match, err = regexp.Compile(m); err != nil {
			return fmt.Errorf("--match: %v", err)
		}
	}
	s, err := lookupSession(p.pos[0])
	if err != nil {
		return err
	}
	code, out := waitForSession(s, idleFor, timeout, max(200*time.Millisecond, poll), match, waitDeps{
		read: func() []string { return readSessionText(s, false, 120) }, alive: pidExists,
		procs: snapshotProcs, sleep: time.Sleep, now: time.Now,
	})
	emit(out)
	if code != 0 {
		return exitStatus(code)
	}
	return nil
}

// ---- name --------------------------------------------------------------------------

func cmdName(args []string) error {
	p, err := parseArgs(args)
	if err != nil {
		return err
	}
	if len(p.pos) < 2 {
		return errors.New(`usage: agents-cli name <ref> "label"`)
	}
	label := strings.TrimSpace(strings.Join(p.pos[1:], " "))
	if label == "" {
		return errors.New("name is empty")
	}
	s, err := lookupSession(p.pos[0])
	if err != nil {
		return err
	}
	dir := stateDir()
	names := loadSavedNames(dir)
	names[nameKey(s.AgentPID, s.startedEpoch)] = savedName{PID: s.AgentPID, StartedEpoch: s.startedEpoch, Name: label, UpdatedAt: nowISO()}
	raw, _ := json.MarshalIndent(names, "", "  ")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "names.json"), append(raw, '\n'), 0o644); err != nil {
		return err
	}
	if s.WindowID != nil {
		terminalSetTitle(s.TTY, s.WindowID, label)
	}
	emit(map[string]interface{}{"ok": true, "pid": s.PID, "agent_pid": s.AgentPID, "name": label})
	return nil
}

// ---- stop ----------------------------------------------------------------------------

type stopDeps struct {
	procs       func() []rawProc
	started     func(int) int64
	kill        func(pid int, sig syscall.Signal) error
	alive       func(int) bool
	closeWindow func(int) bool
	sleep       func(time.Duration)
	now         func() time.Time
	stateDir    string
	selfPID     int
	selfPGID    int
}

func liveStopDeps() stopDeps {
	return stopDeps{procs: snapshotProcs, started: procStartEpoch, kill: syscall.Kill, alive: pidExists,
		closeWindow: closeTerminalWindow, sleep: time.Sleep, now: time.Now, stateDir: stateDir(),
		selfPID: os.Getpid(), selfPGID: syscall.Getpgrp()}
}

// stopSession previews without --confirm. Confirmed, it sends SIGTERM to the
// process group and tree, waits up to 3s, and sends SIGKILL only if the agent
// is still the same process generation (start time unchanged).
func stopSession(s *macSession, confirm *int, closeWindow bool, d stopDeps) (int, map[string]interface{}) {
	procs := d.procs()
	set := map[int]bool{}
	for _, root := range []int{s.PID, s.AgentPID} {
		for _, pid := range descendantPIDs(root, procs) {
			set[pid] = true
		}
	}
	var tree []int
	for pid := range set {
		tree = append(tree, pid)
	}
	sort.Ints(tree)
	var tmux interface{}
	if s.TmuxTarget != "" {
		tmux = s.TmuxTarget
	}
	if confirm == nil {
		return 0, map[string]interface{}{"dry_run": true, "pid": s.PID, "agent_pid": s.AgentPID, "pgid": s.PGID,
			"tool": s.Tool, "kind": s.backend(), "name": s.Name, "task": s.Task, "tty": s.TTY, "window_id": s.WindowID,
			"tmux_target": tmux, "bounds": s.Bounds, "process_tree": tree,
			"confirm_command": fmt.Sprintf("agents-cli stop %d --confirm %d", s.PID, s.PID)}
	}
	if *confirm != s.PID && *confirm != s.AgentPID {
		return 2, map[string]interface{}{"error": fmt.Sprintf("--confirm %d does not match session pid %d (agent_pid %d)", *confirm, s.PID, s.AgentPID),
			"expected_pid": s.PID}
	}
	if s.Self {
		return 2, map[string]interface{}{"error": "refusing to stop the calling session"}
	}
	initial := d.started(s.AgentPID)
	signalAll := func(sig syscall.Signal) {
		if s.PGID > 1 && s.PGID != d.selfPGID {
			_ = d.kill(-s.PGID, sig)
		}
		for i := len(tree) - 1; i >= 0; i-- {
			if tree[i] > 1 && tree[i] != d.selfPID {
				_ = d.kill(tree[i], sig)
			}
		}
	}
	signalAll(syscall.SIGTERM)
	for deadline := d.now().Add(3 * time.Second); d.now().Before(deadline); d.sleep(100 * time.Millisecond) {
		if !d.alive(s.AgentPID) && !d.alive(s.PID) {
			break
		}
	}
	forced := false
	if d.alive(s.AgentPID) || d.alive(s.PID) {
		current := d.started(s.AgentPID)
		if initial == 0 || current == 0 || abs64(current-initial) <= 2 {
			forced = true
			signalAll(syscall.SIGKILL)
			d.sleep(200 * time.Millisecond)
		}
	}
	stillAlive := d.alive(s.AgentPID)
	windowClosed := false
	if !stillAlive && closeWindow && s.WindowID != nil {
		d.sleep(150 * time.Millisecond)
		windowClosed = d.closeWindow(*s.WindowID)
	}
	record := map[string]interface{}{"timestamp": d.now().UTC().Format(time.RFC3339Nano), "pid": s.PID, "agent_pid": s.AgentPID,
		"pgid": s.PGID, "tool": s.Tool, "name": s.Name, "task": s.Task, "tty": s.TTY, "window_id": s.WindowID,
		"tmux_target": tmux, "bounds": s.Bounds, "forced_sigkill": forced, "stopped": !stillAlive, "window_closed": windowClosed}
	appendJSONL(d.stateDir, "stops.jsonl", record)
	if stillAlive {
		return 1, record
	}
	return 0, record
}

func cmdStop(args []string) error {
	p, err := parseArgs(args, "close-window")
	if err != nil {
		return err
	}
	if len(p.pos) != 1 {
		return errors.New("usage: agents-cli stop <ref> [--confirm <pid>] [--close-window]")
	}
	var confirm *int
	if p.has("confirm") {
		n, err := p.intFlag("confirm", 0)
		if err != nil {
			return err
		}
		confirm = &n
	}
	s, err := lookupSession(p.pos[0])
	if err != nil {
		return err
	}
	code, out := stopSession(s, confirm, p.boolean("close-window"), liveStopDeps())
	emit(out)
	if code != 0 {
		return exitStatus(code)
	}
	return nil
}

// ---- jsonl logs ------------------------------------------------------------------------

func nowISO() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func appendJSONL(dir, name string, record map[string]interface{}) {
	if os.MkdirAll(dir, 0o755) != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(record)
	_, _ = f.Write(append(b, '\n'))
}

func readJSONL(dir, name string, since time.Duration, limit int) []map[string]interface{} {
	rows := []map[string]interface{}{}
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return rows
	}
	defer f.Close()
	cutoff := time.Now().Add(-since)
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 64*1024), 4<<20)
	for scan.Scan() {
		var row map[string]interface{}
		if json.Unmarshal(scan.Bytes(), &row) != nil {
			continue
		}
		if since > 0 {
			ts, _ := row["timestamp"].(string)
			if t, err := time.Parse(time.RFC3339Nano, ts); err == nil && t.Before(cutoff) {
				continue
			}
		}
		rows = append(rows, row)
	}
	if limit > 0 && len(rows) > limit {
		rows = rows[len(rows)-limit:]
	}
	return rows
}

func cmdStops(args []string) error {
	p, err := parseArgs(args)
	if err != nil {
		return err
	}
	since, err := p.durationFlag("since", 0)
	if err != nil || since < 0 {
		return errors.New("--since must be a nonnegative duration")
	}
	rows := readJSONL(stateDir(), "stops.jsonl", since, 0)
	emit(map[string]interface{}{"count": len(rows), "stops": rows})
	return nil
}

func cmdSends(args []string) error {
	p, err := parseArgs(args)
	if err != nil {
		return err
	}
	since, err := p.durationFlag("since", 0)
	if err != nil || since < 0 {
		return errors.New("--since must be a nonnegative duration")
	}
	limit, err := p.intFlag("limit", 50)
	if err != nil || limit < 1 || limit > 1000 {
		return errors.New("--limit must be between 1 and 1000")
	}
	rows := readJSONL(stateDir(), "sends.jsonl", since, limit)
	emit(map[string]interface{}{"count": len(rows), "sends": rows})
	return nil
}

func abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}
