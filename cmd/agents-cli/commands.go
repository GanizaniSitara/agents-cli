//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

func cmdLs(args []string) error {
	p, err := parseArgs(args, "all", "fast")
	if err != nil {
		return err
	}
	sessions, _, err := discover(discoverOpts{
		includeDead: p.boolean("all"),
		withScreen:  !p.boolean("fast"),
		toolFilter:  strings.ToLower(p.str("tool", "")),
	})
	if err != nil {
		return err
	}
	if sessions == nil {
		sessions = []Session{}
	}
	emit(map[string]interface{}{"count": len(sessions), "sessions": sessions, "supports_expected_start": true})
	return nil
}

func lookup(ref string) (*Session, procMap, error) {
	sessions, procs, err := discover(discoverOpts{})
	if err != nil {
		return nil, nil, err
	}
	s, err := resolve(ref, sessions)
	if err != nil {
		return nil, nil, err
	}
	return s, procs, nil
}

// A gateway readback identifies a process generation. Refuse a different
// generation even if Windows has since reused the selected PID.
func lookupExpected(p parsed) (*Session, procMap, error) {
	s, procs, err := lookup(p.pos[0])
	if err != nil {
		return nil, nil, err
	}
	if expected := p.str("expect-started", ""); expected != "" && (!s.Alive || s.Started != expected) {
		return nil, nil, errors.New("selected session exited or changed generation")
	}
	return s, procs, nil
}

func cmdTail(args []string) error {
	p, err := parseArgs(args)
	if err != nil {
		return err
	}
	if len(p.pos) < 1 {
		return errors.New("usage: agents-cli tail <ref> [--lines N] [--above N]")
	}
	above, err := p.intFlag("above", 0)
	if err != nil {
		return err
	}
	lines, err := p.intFlag("lines", 0)
	if err != nil {
		return err
	}
	if above < 0 || lines < 0 || (p.has("lines") && lines == 0) {
		return errors.New("--above must be nonnegative and --lines must be positive")
	}
	s, processes, err := lookupExpected(p)
	if err != nil {
		return err
	}
	if err := requirePolling(s); err != nil {
		return err
	}
	r, err := peek(s.PID, above)
	if err != nil {
		return err
	}
	work := agentRuntimeWork(*s, processes, commandLine, startTime)
	state := guessState(s.Tool, r.Lines)
	if s.Tool == "vibe" {
		composer, ok := screenComposer("vibe", r.Lines)
		state, _ = vibeReconcileState(state, ok && composer.draft != "", r.Title, r.Lines, vibeSessionStatus(s.AgentPID, processes))
	}
	emit(map[string]interface{}{
		"pid": s.PID, "tool": s.Tool, "name": s.Name, "title": r.Title,
		"state": agyRuntimeState(state, work), "lines": screenTail(r.Lines, lines), "work_processes": work,
	})
	return nil
}

func cmdSend(args []string) (result error) {
	audit := startSendAudit("send")
	defer func() { audit.finish(result, false) }()
	p, err := parseArgs(args, "no-enter", "force", "stdin", "allow-argv")
	if err != nil {
		return err
	}
	text, err := sendInput(p, os.Stdin)
	if err != nil {
		return err
	}
	audit.input(len(text), !p.boolean("no-enter"), p.boolean("force"), "")
	s, procs, err := lookupExpected(p)
	if err != nil {
		return err
	}
	audit.resolve(s, procs)
	if err := sendable(s); err != nil {
		return err
	}
	if s.Tool == "claude" && procs.ancestorNamed(uint32(windows.GetCurrentProcessId()), "claude.exe") && !p.boolean("force") {
		return errors.New("target is a Claude session and so is the caller: use the native SendMessage tool, or pass --force")
	}
	via := p.str("via", "auto")
	switch via {
	case "auto":
		if s.CanNative && !p.boolean("no-enter") && p.boolean("allow-argv") {
			via = "native"
		} else {
			via = "inject"
		}
	case "inject", "native":
	default:
		return fmt.Errorf("--via must be auto, inject or native (got %q)", via)
	}
	if err := selfSlashRefusal(s, via, text); err != nil {
		return err
	}

	if via == "native" {
		if !p.boolean("allow-argv") {
			return errors.New("Codex queue requires prompt text in process arguments; use injection, or explicitly accept this exposure with --allow-argv")
		}
		if p.boolean("no-enter") {
			return errors.New("--no-enter requires injection; native queue submits immediately")
		}
		if s.Tool != "codex" {
			return fmt.Errorf("native send is only implemented for codex (target is %s)", s.Tool)
		}
		if !s.CanNative {
			return fmt.Errorf("native send unavailable: %s", s.NativeUnavailable)
		}
		thread := firstNonEmpty(s.ThreadID, s.SessionID)
		if thread == "" {
			return errors.New("codex session has no thread id in its launch-info; use --via inject")
		}
		// Use the session's own codex.exe and CODEX_HOME: two Codex installs
		// share this box and a queue aimed at the wrong profile lands nowhere.
		codex := s.Exe
		ctx, cancel := context.WithTimeout(operationContext, 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, codex, "queue", "--thread", thread, "--message", text)
		cmd.WaitDelay = 250 * time.Millisecond
		cmd.Env = append(os.Environ(), "CODEX_HOME="+s.Home)
		if err := audit.dispatch("native"); err != nil {
			return err
		}
		_, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("codex queue failed: %w", err)
		}
		audit.sent(s, "native", true, true)
		return nil
	}
	return deliverInject(audit, s, text, !p.boolean("no-enter"), p.boolean("force"))
}

func sendable(s *Session) error {
	if !s.Alive {
		return fmt.Errorf("session %d is not running", s.PID)
	}
	if s.Variant == "wsl" {
		return errors.New("WSL session supports discovery and reading only")
	}
	return nil
}

// deliverInject types text into the session's console and records the
// outcome. Who may send to whom is the caller's policy, not decided here.
func deliverInject(audit *sendAudit, s *Session, text string, enter, force bool) error {
	if s.Tool == "agy" {
		if err := audit.dispatch("inject"); err != nil {
			return err
		}
		submitted, err := liveAGYConsole.send(s, text, enter, force)
		if err != nil {
			return err
		}
		audit.sent(s, "inject", enter, submitted)
		return nil
	}
	if s.Tool == "copilot" {
		if err := audit.dispatch("inject"); err != nil {
			return err
		}
		submitted, err := liveCopilotConsole.send(s, text, enter)
		if err != nil {
			return err
		}
		audit.sent(s, "inject", enter, submitted)
		return nil
	}
	screen, err := peek(s.PID, 0)
	if err != nil {
		return err
	}
	if err = guardScreenDraft(s.Tool, screen); err != nil {
		return err
	}
	send := inject
	if s.Tool == "gemini" {
		send = liveGeminiConsole.inject
	}
	if err := audit.dispatch("inject"); err != nil {
		return err
	}
	_, composerVisible := screenComposer(s.Tool, screen.Lines)
	verifyDraft := s.Tool == "codex" && enter && composerVisible
	if err := send(s.PID, text, enter && !verifyDraft); err != nil {
		return err
	}
	submitted := false
	if verifyDraft {
		submitted = defaultVerifier.submitCodexDraft(s, text)
	} else if enter && s.Tool != "codex" {
		submitted = defaultVerifier.verify(s, text)
	}
	audit.sent(s, "inject", enter, submitted)
	return nil
}

// selfSlashRefusal blocks injecting a slash command into the caller's own
// session (TECH-211): a window whose console is attached to the caller's
// session (`claude attach <own sid>`) is marked Self, and /rename & co. sent
// there would rename the caller itself. Refused even with --force.
func selfSlashRefusal(s *Session, via, text string) error {
	if s.Self && via == "inject" && strings.HasPrefix(strings.TrimSpace(text), "/") {
		return fmt.Errorf("refusing to inject slash command into session %d: that window hosts your own session (claude attach); use the native SendMessage tool", s.PID)
	}
	return nil
}

func sendInput(p parsed, input io.Reader) (string, error) {
	if len(p.pos) < 1 {
		return "", errors.New("usage: agents-cli send <ref> --stdin, or send <ref> text")
	}
	if p.boolean("stdin") {
		if len(p.pos) != 1 {
			return "", errors.New("--stdin cannot be combined with positional message text")
		}
		text, err := io.ReadAll(input)
		if err != nil {
			return "", errors.New("cannot read message from stdin")
		}
		return string(text), nil
	}
	if len(p.pos) < 2 {
		return "", errors.New("send needs message text or --stdin")
	}
	return strings.Join(p.pos[1:], " "), nil
}

func sendReceipt(s *Session, via string, enter, submitted bool) map[string]interface{} {
	return map[string]interface{}{"pid": s.PID, "tool": s.Tool, "via": via, "enter": enter, "submitted": submitted}
}

var pastedContentRe = regexp.MustCompile(`(?i)\[pasted (content|text)`)

// Retry only when the last input prompt still contains our text or a paste
// pill. Transcript text, unknown screens and permission menus are not evidence
// that Enter was swallowed.
func hasUnsubmittedInput(text string, lines []string, cursorRow ...int) bool {
	return hasUnsubmittedToolInput("other", text, lines, cursorRow...)
}

func hasUnsubmittedToolInput(tool, text string, lines []string, cursorRow ...int) bool {
	if tool == "opencode" {
		composer, ok := screenComposer(tool, lines)
		if !ok || composer.draft == "" {
			return false
		}
		prefix := []rune(strings.TrimSpace(strings.SplitN(text, "\n", 2)[0]))
		if len(prefix) > 30 {
			prefix = prefix[:30]
		}
		return len(prefix) > 0 && strings.Contains(composer.draft, string(prefix))
	}
	if len(cursorRow) > 0 {
		row := cursorRow[0]
		if row < 0 || row >= len(lines) {
			return false
		}
		// Only the cursor's input row is evidence; never search quoted history.
		lines = lines[row : row+1]
	} else if composer, ok := screenComposer("other", lines); ok {
		lines = lines[composer.start:composer.end]
	} else {
		return false
	}
	prefix := []rune(strings.TrimSpace(strings.SplitN(text, "\n", 2)[0]))
	if len(prefix) > 30 {
		prefix = prefix[:30]
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "❯") && !strings.HasPrefix(line, "›") && !strings.HasPrefix(line, ">") {
			continue
		}
		if idleRe.MatchString(line) {
			return false
		}
		return pastedContentRe.MatchString(line) || (len(prefix) > 0 && strings.Contains(line, string(prefix)))
	}
	return false
}

// isSubmitted checks whether an injected input was submitted and is executing or completed.
// Returns true if a busy marker is visible (Working, spinners, esc to interrupt),
// if a prompt dialog appeared, or if the composer cleared back to an idle prompt without
// the unsubmitted paste/text.
func isSubmitted(tool, text string, lines []string, cursorRow ...int) bool {
	if tool == "codex" {
		composer, ok := screenComposer(tool, lines)
		if !ok || composer.draft != "" {
			return false
		}
		return len(cursorRow) == 0 || cursorRow[0] >= composer.start && cursorRow[0] < composer.end
	}
	if tool == "opencode" {
		composer, ok := screenComposer(tool, lines)
		if !ok || composer.draft != "" {
			return false
		}
		return len(cursorRow) == 0 || cursorRow[0] >= composer.start && cursorRow[0] < composer.end
	}
	tail := trimBlankTail(lines)
	if len(tail) == 0 {
		return false
	}
	if len(tail) > 18 {
		tail = tail[len(tail)-18:]
	}
	if hasUnsubmittedToolInput(tool, text, lines, cursorRow...) {
		return false
	}

	for _, l := range tail {
		if pastedContentRe.MatchString(l) {
			return false
		}
	}

	st := guessState(tool, lines)
	if st == "busy" || st == "prompt" {
		return true
	}

	hasIdle := false
	for _, l := range tail {
		if idleRe.MatchString(strings.TrimSpace(l)) {
			hasIdle = true
			break
		}
	}
	if !hasIdle {
		return false
	}

	trimmed := strings.TrimSpace(text)
	if trimmed != "" {
		runes := []rune(trimmed)
		prefix := string(runes)
		if len(runes) > 30 {
			prefix = string(runes[:30])
		}
		start := 0
		if len(tail) > 4 {
			start = len(tail) - 4
		}
		for _, l := range tail[start:] {
			if strings.Contains(l, prefix) {
				return false
			}
		}
	}
	return true
}

type submissionVerifier struct {
	peek  func(uint32, int) (*peekResult, error)
	key   func(uint32, string, string) error
	alive func(uint32) bool
	sleep func(time.Duration)
	now   func() time.Time
}

var defaultVerifier = submissionVerifier{
	peek:  peek,
	key:   keyFor,
	alive: isAlive,
	sleep: time.Sleep,
	now:   time.Now,
}

func peekCursorRow(r *peekResult) []int {
	if r.CursorRow > 0 {
		return []int{r.CursorRow - 1}
	}
	return nil
}

func (v submissionVerifier) waitFor(s *Session, text string, timeout time.Duration) bool {
	v.sleep(100 * time.Millisecond)
	deadline := v.now().Add(timeout)
	for {
		r, err := v.peek(s.PID, 0)
		if err != nil {
			if s.Tool != "codex" && !v.alive(s.PID) {
				return true
			}
			return false
		}
		if isSubmitted(s.Tool, text, r.Lines, peekCursorRow(r)...) {
			return true
		}
		if !v.now().Before(deadline) {
			return false
		}
		v.sleep(150 * time.Millisecond)
	}
}

func (v submissionVerifier) verify(s *Session, text string) bool {
	return v.verifyWithin(s, text, 1200*time.Millisecond)
}

func (v submissionVerifier) verifyWithin(s *Session, text string, timeout time.Duration) bool {
	// An explicit send includes bounded delivery verification. Mute continues
	// to suppress background discovery and tail/wait; it is never changed here.
	if v.waitFor(s, text, timeout) {
		return true
	}
	// Re-read immediately before retrying so a dialog or failed screen read
	// cannot cause an unsolicited Enter.
	r, err := v.peek(s.PID, 0)
	if err != nil || guessState(s.Tool, r.Lines) == "prompt" {
		return false
	}
	if s.Tool == "codex" {
		if isSubmitted(s.Tool, text, r.Lines, peekCursorRow(r)...) {
			return true
		}
		if !codexDraftMatches(text, r.Lines) {
			return false
		}
	} else if !hasUnsubmittedToolInput(s.Tool, text, r.Lines, peekCursorRow(r)...) {
		return false
	}
	if err := v.key(s.PID, s.Tool, "enter"); err != nil {
		return false
	}
	return v.waitFor(s, text, timeout)
}

func codexDraftMatches(text string, lines []string) bool {
	composer, ok := screenComposer("codex", lines)
	if !ok || composer.draft == "" {
		return false
	}
	// Codex wraps long paths mid-word and drops injected line feeds, so only
	// the non-space characters are comparable.
	return strings.Join(strings.Fields(composer.draft), "") == strings.Join(strings.Fields(text), "") ||
		pastedContentRe.MatchString(composer.draft)
}

func (v submissionVerifier) submitCodexDraft(s *Session, text string) bool {
	// The initial empty frame can outlive injection while Codex is busy.
	// Observe the draft before Enter so that frame cannot confirm delivery.
	// Painting takes seconds on a loaded machine.
	start := v.now()
	deadline := start.Add(10 * time.Second)
	last := ""
	for {
		r, err := v.peek(s.PID, 0)
		if err != nil || guessState(s.Tool, r.Lines) == "prompt" {
			return false
		}
		if codexDraftMatches(text, r.Lines) {
			// A paste pill appears before the rest of the paste, and Enter
			// inside the burst becomes a newline. Wait until it settles.
			composer, _ := screenComposer("codex", r.Lines)
			if !pastedContentRe.MatchString(composer.draft) || composer.draft == last {
				break
			}
			last = composer.draft
		}
		if !v.now().Before(deadline) {
			return false
		}
		v.sleep(150 * time.Millisecond)
	}
	painted := v.now().Sub(start)
	if err := v.key(s.PID, s.Tool, "enter"); err != nil {
		return false
	}
	// The cleared composer paints as slowly as the draft did.
	timeout := min(max(1200*time.Millisecond, 2*painted), 5*time.Second)
	return v.verifyWithin(s, text, timeout)
}

func screenTail(lines []string, count int) []string {
	if count == 0 {
		return lines
	}
	lines = trimBlankTail(lines)
	if len(lines) > count {
		return lines[len(lines)-count:]
	}
	return lines
}

func cmdKey(args []string) (result error) {
	audit := startSendAudit("key")
	defer func() { audit.finish(result, false) }()
	p, err := parseArgs(args)
	if err != nil {
		return err
	}
	if len(p.pos) < 2 {
		return errors.New("usage: agents-cli key <ref> enter|escape|ctrl-c|ctrl-u|tab|up|down|backspace")
	}
	key := strings.ToLower(p.pos[1])
	if _, ok := namedKeys[key]; !ok {
		if _, ok := vtKeys[key]; !ok {
			return errors.New("unknown key")
		}
	}
	audit.input(0, key == "enter", false, key)
	s, procs, err := lookupExpected(p)
	if err != nil {
		return err
	}
	audit.resolve(s, procs)
	if s.Variant == "wsl" {
		return errors.New("WSL session supports discovery and reading only")
	}
	if err := audit.dispatch("inject"); err != nil {
		return err
	}
	if err := keyFor(s.PID, s.Tool, p.pos[1]); err != nil {
		return err
	}
	audit.finish(nil, false)
	out := map[string]interface{}{"pid": s.PID, "tool": s.Tool, "key": key}
	audit.addReceipt(out)
	emit(out)
	return nil
}

func cmdWait(args []string) error {
	start := time.Now()
	p, err := parseArgs(args)
	if err != nil {
		return err
	}
	if len(p.pos) < 1 {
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
	if timeout <= 0 || idleFor < 0 {
		return errors.New("--timeout must be positive and --idle-for nonnegative")
	}
	var match *regexp.Regexp
	if m := p.str("match", ""); m != "" {
		if match, err = regexp.Compile(m); err != nil {
			return fmt.Errorf("--match: %v", err)
		}
	}
	s, _, err := lookup(p.pos[0])
	if err != nil {
		return err
	}
	if err := requirePolling(s); err != nil {
		return err
	}
	deadline := start.Add(timeout)
	var last string
	lastChange := start
	var lines []string
	for {
		if !time.Now().Before(deadline) {
			return emitWait(s, "timeout", start, lines)
		}
		// Honour a mute issued by another coordinator while wait is running.
		if a, ok := adoptedFor(readAdopted(), s.PID, startTime(s.PID)); ok && a.PollingMuted {
			s.PollingMuted = true
			return requirePolling(s)
		}
		r, err := peek(s.PID, 0)
		if err != nil {
			if !isAlive(s.PID) {
				emit(map[string]interface{}{"pid": s.PID, "reason": "exited", "elapsed": time.Since(start).Round(time.Second).String()})
				return nil
			}
			return err
		}
		if r.Title != "" {
			s.Title = r.Title
		}
		lines = r.Lines
		screen := strings.Join(r.Lines, "\n")
		if match != nil && match.MatchString(screen) {
			return emitWait(s, "match", start, lines)
		}
		if screen != last {
			last = screen
			lastChange = time.Now()
		} else if time.Since(lastChange) >= idleFor && waitCanIdle(s.Tool, lines) {
			if s.Tool == "vibe" {
				composer, ok := screenComposer("vibe", lines)
				st, _ := vibeReconcileState(guessState("vibe", lines), ok && composer.draft != "", s.Title, lines, vibeSessionStatus(s.AgentPID, nil))
				if st != "idle" {
					goto sleepWait
				}
			}
			return emitWait(s, "idle", start, lines)
		}
	sleepWait:
		if time.Now().After(deadline) {
			return emitWait(s, "timeout", start, lines)
		}
		time.Sleep(min(2*time.Second, time.Until(deadline)))
	}
}

func emitWait(s *Session, reason string, start time.Time, lines []string) error {
	tail := trimBlankTail(lines)
	if len(tail) > 12 {
		tail = tail[len(tail)-12:]
	}
	state := guessState(s.Tool, lines)
	if s.Tool == "vibe" {
		composer, ok := screenComposer("vibe", lines)
		state, _ = vibeReconcileState(state, ok && composer.draft != "", s.Title, lines, vibeSessionStatus(s.AgentPID, nil))
	}
	emit(map[string]interface{}{
		"pid": s.PID, "tool": s.Tool, "name": s.Name, "reason": reason,
		"elapsed": time.Since(start).Round(time.Second).String(),
		"state":   state, "tail": tail,
	})
	return nil
}

func cmdMute(args []string, muted bool) error {
	p, err := parseArgs(args)
	if err != nil {
		return err
	}
	if len(p.pos) != 1 || len(p.flags) != 0 {
		return errors.New("usage: agents-cli mute|unmute <ref>")
	}
	s, _, err := lookup(p.pos[0]) // metadata only; never peek to mute
	if err != nil {
		return err
	}
	started := startTime(s.PID)
	if !s.Alive || started.IsZero() {
		return fmt.Errorf("cannot identify live process start time for session %d", s.PID)
	}
	m := readAdopted()
	a, _ := adoptedFor(m, s.PID, started)
	a.Tool = s.Tool
	a.Start = started.Format(time.RFC3339)
	a.PollingMuted = muted
	if a.Added == "" {
		a.Added = time.Now().UTC().Format(time.RFC3339)
	}
	m[strconv.FormatUint(uint64(s.PID), 10)] = a
	if err := writeAdopted(m); err != nil {
		return err
	}
	emit(map[string]interface{}{"pid": s.PID, "polling_muted": muted})
	return nil
}

func cmdName(args []string) error {
	p, err := parseArgs(args)
	if err != nil {
		return err
	}
	if len(p.pos) < 2 {
		return errors.New(`usage: agents-cli name <ref> "label"`)
	}
	s, _, err := lookupExpected(p)
	if err != nil {
		return err
	}
	m := readAdopted()
	key := strconv.FormatUint(uint64(s.PID), 10)
	a := m[key]
	requested := strings.Join(p.pos[1:], " ")
	a.setName(requested)
	if a.Name == "" {
		return errors.New("name is empty")
	}
	if a.Tool == "" {
		a.Tool = s.Tool
	}
	if t := startTime(s.PID); !t.IsZero() {
		a.Start = t.Format(time.RFC3339)
	}
	if a.Added == "" {
		a.Added = time.Now().UTC().Format(time.RFC3339)
	}
	m[key] = a
	if err := writeAdopted(m); err != nil {
		return err
	}
	out := map[string]interface{}{"pid": s.PID, "name": a.Name, "tool": a.Tool}
	if a.Name != requested {
		out["shortened_from"] = requested
	}
	emit(out)
	return nil
}

func cmdAdopt(args []string) error {
	p, err := parseArgs(args)
	if err != nil {
		return err
	}
	if len(p.pos) < 1 {
		return errors.New("usage: agents-cli adopt <pid> --tool T [--name L]")
	}
	pid64, err := strconv.ParseUint(p.pos[0], 10, 32)
	if err != nil {
		return fmt.Errorf("adopt needs a numeric pid")
	}
	pid := uint32(pid64)
	if !isAlive(pid) {
		return fmt.Errorf("pid %d is not running", pid)
	}
	tool := strings.ToLower(p.str("tool", ""))
	if tool == "" {
		return errors.New("--tool is required (claude|codex|agy|qwen|opencode|copilot|gemini|vibe|other)")
	}
	m := readAdopted()
	key := p.pos[0]
	a := m[key]
	a.Tool = tool
	if n := p.str("name", ""); n != "" {
		a.setName(n)
	}
	if t := startTime(pid); !t.IsZero() {
		a.Start = t.Format(time.RFC3339)
	}
	a.Added = time.Now().UTC().Format(time.RFC3339)
	m[key] = a
	if err := writeAdopted(m); err != nil {
		return err
	}
	emit(map[string]interface{}{"pid": pid, "tool": a.Tool, "name": a.Name, "adopted": true})
	return nil
}
