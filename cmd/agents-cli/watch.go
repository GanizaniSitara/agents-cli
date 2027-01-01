//go:build windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procGetForegroundWindow = watchUser.NewProc("GetForegroundWindow")
	procGetConsoleWindow    = k32.NewProc("GetConsoleWindow")
	procFlashWindowEx       = watchUser.NewProc("FlashWindowEx")
)

type watchBatch struct {
	ReadingRoot    string             `json:"reading_root,omitempty"`
	Cooldowns      watchCooldowns     `json:"cooldowns,omitempty"`
	CurrentDesktop string             `json:"current_desktop,omitempty"`
	Desktops       []watchDesktop     `json:"desktops,omitempty"`
	Stage          string             `json:"stage,omitempty"`
	Failures       []watchReaderError `json:"failures,omitempty"`
	ReadingPID     uint32             `json:"reading_pid,omitempty"`
	ScanMillis     int64              `json:"scan_ms,omitempty"`
	Partial        bool               `json:"partial,omitempty"`
	Alive          map[uint32]string  `json:"alive,omitempty"`
	Unavailable    []uint32           `json:"unavailable,omitempty"`
	Samples        []watchSample      `json:"samples"`
	Parked         []watchSample      `json:"parked,omitempty"`
	Error          string             `json:"error,omitempty"`
	ConsoleEvents  uint64             `json:"console_events"`
}

type watchReceipt struct {
	BuildCommit       string                         `json:"build_commit"`
	ErrorCode         string                         `json:"error_code"`
	ReaderStage       string                         `json:"reader_stage"`
	LastReaderError   *watchReaderError              `json:"last_reader_error,omitempty"`
	LastConsoleError  *watchReaderError              `json:"last_console_error,omitempty"`
	ReaderErrorCounts map[string]uint64              `json:"reader_error_counts,omitempty"`
	ReaderRestarts    int                            `json:"reader_restarts"`
	ReadingPID        uint32                         `json:"reading_pid,omitempty"`
	LastScanMillis    int64                          `json:"last_scan_ms,omitempty"`
	Shortcuts         map[string]watchShortcutHealth `json:"shortcuts,omitempty"`
	PID               uint32                         `json:"pid"`
	Started           string                         `json:"started"`
	Updated           time.Time                      `json:"updated"`
	Rows              []watchEntry                   `json:"stopped"`
	Sessions          []watchEntry                   `json:"sessions"`
	Error             string                         `json:"error,omitempty"`
	ConsoleEvents     uint64                         `json:"console_events"`
	Coverage          map[string]map[string]int      `json:"coverage"`
	CurrentDesktop    string                         `json:"current_desktop"`
	PanelRows         []watchEntry                   `json:"panel_rows"`
	PanelSummary      []string                       `json:"panel_summary"`
	PanelSections     []watchPanelSummary            `json:"panel_sections"`
}

type watchApp struct {
	master            *masterFeed
	exitRequested     atomic.Bool
	settings          atomic.Pointer[watchSettings]
	output            *watchOutput
	started           string
	desktop           atomic.Pointer[watchDesktopState]
	shelfCount        atomic.Int64
	shelfPending      atomic.Pointer[map[string]bool]
	ui                watchUIProbe
	selectionID       uint64 // panel thread only
	selectTerminal    func(watchTerminalRequest)
	policyQueue       chan watchSample
	policyAttempts    watchPolicyAttempts
	problemCode       string
	readerStage       string
	cooldowns         watchCooldowns
	readingRoot       string
	desktopRetryAt    time.Time
	lastReaderError   *watchReaderError
	lastConsoleError  *watchReaderError
	readerErrorCounts map[string]uint64
	readerRestarts    int
	readingPID        uint32
	lastScanMillis    int64
	shortcuts         map[string]watchShortcutHealth
	mu                sync.Mutex
	tracker           *watchTracker
	dir               string
	problem           string
	shelfProblem      string
	stop              chan struct{}
	consoleEvents     uint64
	coverage          map[string]map[string]int
	flashes           watchFlashController
	agentRecords      watchAgentRecords
	foregroundLift    watchForegroundLift
	// moveWindowToDesktop pulls a foreign-desktop window onto the current
	// desktop during an explicit selection. nil uses watchMoveWindowBounded.
	// Only the activation path may call it; background refresh never does.
	moveWindowToDesktop func(hwnd uintptr, desktopID string) error
}

func watchDirectory(p parsed) (string, error) {
	if p.has("state-dir") {
		return p.str("state-dir", ""), nil
	}
	d, err := os.UserCacheDir()
	return filepath.Join(d, "agents-cli", "watch"), err
}

func runWatch(args []string) error {
	if args[0] == "_watch-worker" {
		var after uint64
		cooldowns := watchCooldowns{}
		if len(args) >= 2 {
			after, _ = strconv.ParseUint(args[1], 10, 32)
		}
		if len(args) >= 3 && args[2] == "--cooldowns-stdin" {
			if err := json.NewDecoder(os.Stdin).Decode(&cooldowns); err != nil {
				return err
			}
		}
		dir, _ := watchDirectory(parsed{})
		if len(args) >= 4 {
			dir = args[3]
		}
		var desktopRetryAt time.Time
		if len(args) > 4 {
			millis, err := strconv.ParseInt(args[4], 10, 64)
			if err != nil {
				return err
			}
			desktopRetryAt = time.UnixMilli(millis)
		}
		return watchWorker(uint32(after), cooldowns, dir, desktopRetryAt)
	}
	help := len(args) == 1
	for _, arg := range args[1:] {
		if arg == "--help" || arg == "-h" {
			help = true
		}
	}
	if help || args[1] == "help" {
		printHelp()
		return nil
	}
	p, err := parseArgs(args[1:])
	if err != nil {
		return err
	}
	if len(p.pos) != 1 {
		return fmt.Errorf("use watch start|run|list|stop [--stable 2s] [--state-dir DIR]")
	}
	dir, err := watchDirectory(p)
	if err != nil {
		return err
	}
	statePath := filepath.Join(dir, "status.json")
	if p.pos[0] == "monitors" {
		emit(watchMonitors())
		return nil
	}
	if p.pos[0] == "desktops" {
		emit(watchDesktops())
		return nil
	}
	switch p.pos[0] {
	case "autostart":
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		enabled, err := watchAutostartRegistry(watchAutostartKey, watchAutostartCommand(exe, dir), p.str("action", "status"))
		result := watchAutostartResult{Enabled: enabled}
		if err != nil {
			result.Error = err.Error()
		}
		emit(result)
		return nil
	case "list", "stop":
		b, err := os.ReadFile(statePath)
		if err != nil {
			return err
		}
		var r watchReceipt
		if err := json.Unmarshal(b, &r); err != nil {
			return err
		}
		if startTime(r.PID).Format(time.RFC3339Nano) != r.Started || !isAlive(r.PID) {
			return fmt.Errorf("watcher is not running; status is stale")
		}
		if p.pos[0] == "stop" {
			return os.WriteFile(filepath.Join(dir, "stop"), []byte(r.Started), 0600)
		}
		if time.Since(r.Updated) > 10*time.Second {
			return fmt.Errorf("watcher has not updated for %s", time.Since(r.Updated).Round(time.Second))
		}
		rows := []map[string]interface{}{}
		for _, row := range r.Rows {
			rows = append(rows, map[string]interface{}{"pid": row.Sample.PID, "tool": row.Sample.Tool, "name": firstNonEmpty(row.Sample.Name, row.Sample.Title), "desktop": row.Sample.Desktop, "waiting_on": firstNonEmpty(row.Sample.Reason, watchReason(row.Sample.State)), "stopped_for": time.Since(row.Since).Round(time.Second).String(), "agents": row.Sample.Agents, "phase": row.Sample.Phase})
		}
		emit(map[string]interface{}{"pid": r.PID, "updated": r.Updated, "stopped": rows, "sessions": r.Sessions, "error": r.Error, "error_code": r.ErrorCode, "reader_stage": r.ReaderStage, "last_reader_error": r.LastReaderError, "last_console_error": r.LastConsoleError, "reader_error_counts": r.ReaderErrorCounts, "build_commit": r.BuildCommit, "coverage": r.Coverage, "shortcuts": r.Shortcuts, "reader_restarts": r.ReaderRestarts, "reading_pid": r.ReadingPID, "last_scan_ms": r.LastScanMillis})
		return nil
	case "start":
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		childArgs := append([]string{"watch", "run"}, args[2:]...)
		output, err := openWatchOutput(dir)
		if err != nil {
			return fmt.Errorf("watcher diagnostic log: %w", err)
		}
		defer output.Close()
		cmd := watchBackgroundCommand(exe, childArgs, output)
		if err := cmd.Start(); err != nil {
			return err
		}
		pid := cmd.Process.Pid
		defer cmd.Process.Release()
		for until := time.Now().Add(12 * time.Second); time.Now().Before(until); {
			if b, err := os.ReadFile(statePath); err == nil {
				var r watchReceipt
				if json.Unmarshal(b, &r) == nil && r.PID == uint32(pid) {
					emit(map[string]interface{}{"started": true, "pid": pid, "state_dir": dir})
					return nil
				}
			}
			if !isAlive(uint32(pid)) {
				return fmt.Errorf("watcher exited; another watcher may already be running")
			}
			time.Sleep(100 * time.Millisecond)
		}
		return fmt.Errorf("watcher start receipt timed out (pid %d); inspect watch list before retrying", pid)
	case "run":
	default:
		return fmt.Errorf("unknown watch command %q", p.pos[0])
	}
	stable, err := p.durationFlag("stable", 2*time.Second)
	if err != nil || stable < time.Second {
		return fmt.Errorf("--stable must be at least 1s")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	hash := sha256.Sum256([]byte(strings.ToLower(absolute)))
	mutex, err := windows.CreateMutex(nil, false, windows.StringToUTF16Ptr(fmt.Sprintf("Local\\AgentsCLIWatch-%x", hash[:8])))
	if err != nil {
		return fmt.Errorf("watcher singleton: %w", err)
	}
	defer windows.CloseHandle(mutex)
	// Keep the interactive panel process at normal priority (even if launched
	// by a below-normal parent) so window dragging and clicks are never starved;
	// only the background console reader worker runs at below-normal priority.
	windows.SetPriorityClass(windows.CurrentProcess(), windows.NORMAL_PRIORITY_CLASS)
	app := &watchApp{tracker: newWatchTracker(stable), dir: dir, stop: make(chan struct{}), policyQueue: make(chan watchSample, 16), policyAttempts: watchPolicyAttempts{}}
	if data, err := os.ReadFile(statePath); err == nil {
		var prior watchReceipt
		if json.Unmarshal(data, &prior) == nil {
			for _, saved := range prior.Sessions {
				if (saved.Pinned || saved.Parked) && watchTargetProblem(saved.Sample, watchReadTarget(saved.Sample)) == "" {
					entry := saved
					app.tracker.entries[entry.Sample.PID] = &entry
				}
			}
		}
	}
	// The read worker inherits this; it decides whether screen text reaches the feed.
	if _, err := os.Stat(filepath.Join(dir, feedTextMarker)); err == nil {
		if err = os.Setenv("AGENTS_FEED_TEXT", "1"); err != nil {
			return err
		}
	}
	socket := os.Getenv("AGENTS_MASTER_SOCKET")
	if socket == "" {
		if _, err := os.Stat(filepath.Join(dir, "master-subscription.json")); err == nil {
			socket = filepath.Join(absolute, "master.sock")
			if err = os.Setenv("AGENTS_MASTER_SOCKET", socket); err != nil {
				return err
			}
		}
	}
	if socket != "" {
		app.master = newMasterFeed()
		app.master.next = uint64(time.Now().UnixMicro())
		listener, err := masterListen(socket, app.master, app.masterReply)
		if err != nil {
			return err
		}
		defer listener.Close()
	}
	if p.has("monitor") {
		number, err := p.intFlag("monitor", 0)
		if err != nil {
			return err
		}
		found := false
		for _, m := range watchMonitors() {
			if m.Number == number {
				settings := loadWatchSettings(dir)
				settings.Monitor = m.Device
				settings.Hidden = false
				if err := saveWatchSettings(dir, settings); err != nil {
					return err
				}
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("monitor %d is not connected", number)
		}
	}
	collected := make(chan struct{})
	app.started = startTime(uint32(os.Getpid())).Format(time.RFC3339Nano)
	if app.master != nil {
		go app.runMasterSubscription(time.Second, queueMasterWake)
	}
	app.rememberSettings(loadWatchSettings(dir))
	app.output = &watchOutput{}
	outputDone := make(chan struct{})
	go func() { defer close(outputDone); app.writeOutput() }()
	go app.monitorStop()
	defer func() {
		close(app.stop)
		// Let the collector cancel and reap its own reader before exiting.
		select {
		case <-collected:
		case <-time.After(2 * time.Second):
		}
		// Normal exit flushes pending settings; a stuck filesystem must not
		// turn watcher exit into an unbounded wait.
		select {
		case <-outputDone:
		case <-time.After(250 * time.Millisecond):
		}
	}()
	app.save()
	go app.policyInterruptLoop()
	go func() { defer close(collected); app.collect() }()
	watchRuntimeEvent(dir, "started", "", 0)
	err = watchPanel(app)
	stage := "normal"
	if err != nil {
		stage = "error"
	}
	watchRuntimeEvent(dir, "exit", stage, 0)
	return err
}

// One persistent detached copy attaches sequentially, reusing the established
// classifier. There is no per-window/per-tick process creation. Its watchdog
// bounds even a blocked Windows syscall, independently of the parent's heartbeat.
func watchWorker(afterPID uint32, cooldowns watchCooldowns, dir string, desktopRetryAt time.Time) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	windows.SetPriorityClass(windows.CurrentProcess(), windows.BELOW_NORMAL_PRIORITY_CLASS)
	initialDeadline := time.AfterFunc(watchReadDeadline, func() { os.Exit(2) })
	var manager *watchDesktopManager
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	drain, unhook, hooked := watchConsoleEvents()
	defer unhook()
	initialDeadline.Stop()
	var desktops []watchDesktop
	var sessions []Session
	type cachedScreen struct {
		sample      watchSample
		desktopRead time.Time
		readAt      time.Time
	}
	cache := map[uint32]cachedScreen{}
	nextDiscovery := time.Time{}
	encoder := json.NewEncoder(os.Stdout)
	var eventCount uint64
	if cooldowns == nil {
		cooldowns = watchCooldowns{}
	}
	for {
		scanStarted := time.Now()
		deadline := time.AfterFunc(watchReadDeadline, func() { os.Exit(2) })
		batch := watchBatch{Alive: map[uint32]string{}, Stage: "discovery"}
		published := 0
		if err := watchPublishProgress(batch, &published, encoder.Encode, deadline.Reset); err != nil {
			return err
		}
		batch.Stage = "desktop"
		if err := watchPublishProgress(batch, &published, encoder.Encode, deadline.Reset); err != nil {
			return err
		}
		desktopDeferred := scanStarted.Before(desktopRetryAt)
		if !desktopDeferred {
			if release == nil {
				manager, release = openWatchDesktopManager()
			}
			desktops = watchDesktops()
			batch.Desktops, batch.CurrentDesktop = desktops, watchCurrentDesktop()
		} else {
			// Explorer timed out recently: keep to what the registry holds.
			desktops = watchDesktops()
			batch.Desktops, batch.CurrentDesktop = desktops, watchRegistryCurrentDesktop()
		}
		batch.Stage = "discovery"
		if err := watchPublishProgress(batch, &published, encoder.Encode, deadline.Reset); err != nil {
			return err
		}
		adopted := readAdopted()
		namingEnabled := loadWatchSettings(dir).SuggestSessionNames
		names := watchReadNames(dir)
		parked := watchParkedSamples(dir, os.Getppid())
		dirty := drain()
		foreground, _, _ := procGetForegroundWindow.Call()
		eventCount += uint64(len(dirty))
		batch.ConsoleEvents = eventCount
		if time.Now().After(nextDiscovery) {
			found, _, err := discover(discoverOpts{progress: func(pid uint32) error {
				batch.Stage, batch.ReadingPID = "discovery", pid
				if pid != 0 {
					batch.Stage = "discovery.command-line"
				}
				return watchPublishProgress(batch, &published, encoder.Encode, deadline.Reset)
			}})
			if err != nil {
				batch.Error = err.Error()
				batch.Failures = append(batch.Failures, watchReaderError{Code: "WR107", Stage: "discovery", Detail: batch.Error})
				nextDiscovery = time.Now().Add(2 * time.Second)
			} else {
				sessions = found
				nextDiscovery = time.Now().Add(5 * time.Second)
			}
		}
		if err := watchPublishProgress(batch, &published, encoder.Encode, deadline.Reset); err != nil {
			return err
		}
		// One inexpensive process enumeration for AGY/Copilot/Vibe rows, never parallel.
		var runtimeProcesses procMap
		for _, s := range sessions {
			if (s.Tool == "agy" || s.Tool == "copilot" || s.Tool == "vibe") && !s.PollingMuted && parked[s.PID].RootStarted == "" {
				runtimeProcesses, _ = snapshot()
				break
			}
		}
		ordered := watchReadOrder(sessions, afterPID)
		var focusedPID uint32
		for _, s := range ordered {
			if cached := cache[s.PID]; foreground != 0 && cached.sample.HWND == foreground {
				focusedPID = s.PID
				break
			}
		}
		for _, s := range watchPreferRead(ordered, focusedPID) {
			batch.Stage = "read"
			batch.ReadingPID, batch.ReadingRoot = s.PID, ""
			if err := watchPublishProgress(batch, &published, encoder.Encode, deadline.Reset); err != nil {
				return err
			}
			if !s.Alive || s.Kind != "window" || s.PollingMuted {
				continue
			}
			started, _ := time.Parse(time.RFC3339Nano, s.Started)
			if entry, ok := adoptedFor(adopted, s.PID, started); ok && entry.PollingMuted {
				continue
			}
			rootStarted := startTime(s.PID)
			if rootStarted.IsZero() || rootStarted.Format(time.RFC3339) != normalizeWatchStart(s.Started) {
				continue
			}
			batch.Alive[s.PID] = rootStarted.Format(time.RFC3339Nano)
			if saved := parked[s.PID]; saved.RootStarted == batch.Alive[s.PID] {
				delete(cache, s.PID) // Force a fresh console sample on the first unparked pass.
				batch.Parked = append(batch.Parked, watchParkedIdentity(saved, s, watchWindowTitle(saved.HWND), names, namingEnabled))
				continue
			}
			batch.ReadingRoot = batch.Alive[s.PID]
			if cooldowns.active(s.PID, batch.ReadingRoot, time.Now()) {
				batch.Unavailable = append(batch.Unavailable, s.PID)
				continue
			}
			previous := cache[s.PID]
			if s.Tool != "agy" && s.Tool != "copilot" && hooked && previous.sample.RootStarted == rootStarted.Format(time.RFC3339Nano) && previous.sample.Started == s.Started && previous.sample.HWND != 0 && previous.sample.State != "busy" && previous.sample.State != "error" && previous.sample.State != "unknown" && !watchScreenDirty(previous.sample, dirty) && time.Since(previous.readAt) < watchScreenCacheLifetime(previous.sample.HWND, foreground) {
				s.State, s.Title = previous.sample.State, previous.sample.Title
				s.DraftPresent = previous.sample.DraftPresent
				sample := previous.sample
				sample.Session = s
				watchApplyNameRecordWithProcs(&sample, names, namingEnabled, runtimeProcesses, true)
				batch.Samples = append(batch.Samples, sample)
				continue
			}
			step := func(stage string) error {
				batch.Stage = stage
				return watchPublishProgress(batch, &published, encoder.Encode, deadline.Reset)
			}
			if err := step("read.runtime"); err != nil {
				return err
			}
			work := agentRuntimeWork(s, runtimeProcesses, commandLine, startTime)
			r := peekWithBlankRetry(func() *peekResult { return doPeekProgress(s.PID, 0, step) }, time.Sleep)
			if r.Error != "" {
				failure := watchReaderError{Code: "WR108", Stage: "read", PID: s.PID, Detail: r.Error}
				if r.accessDenied {
					backoff := cooldowns.deferRead(s.PID, batch.ReadingRoot, true, time.Now())
					failure.Cooldown = &backoff
				} else {
					delete(cooldowns, s.PID)
				}
				// Publish immediately so a later watchdog exit cannot lose this failure.
				if err := watchPublishFailure(batch, failure, encoder.Encode); err != nil {
					return err
				}
				if previous.sample.HWND != 0 && previous.sample.Started == s.Started && previous.sample.RootStarted == rootStarted.Format(time.RFC3339Nano) {
					failed := previous.sample
					failed = watchUnavailableSample(failed, "console read unavailable; retrying")
					failed.Signature = r.Error
					failed.WorkProcesses = work
					if work > 0 {
						failed.State, failed.Phase, failed.Reason = "busy", "working", "child command active; console unavailable"
					}
					previous.sample = failed
					cache[s.PID] = previous
					batch.Samples = append(batch.Samples, failed)
				} else {
					batch.Unavailable = append(batch.Unavailable, s.PID)
				}
				continue
			}
			delete(cooldowns, s.PID)
			if err := step("read.window"); err != nil {
				return err
			}
			hwnd, _, _ := procGetConsoleWindow.Call()
			consoleHWND := hwnd
			hwnd = watchConsolePresentation(hwnd)
			if hwnd == 0 {
				batch.Unavailable = append(batch.Unavailable, s.PID)
				continue
			} // Detached or unowned pseudo consoles have no presentation window.
			s.Title = r.Title
			if s.Tool == "claude" && !s.ReadOnly {
				s.Title = watchRestoreClaudeCaption(r.Title, r.Lines)
			}
			digest := sha256.Sum256([]byte(strings.Join(r.Lines, "\n")))
			signature := hex.EncodeToString(digest[:8])
			if s.Tool != "agy" && s.Tool != "copilot" && s.Tool != "vibe" && previous.sample.RootStarted == rootStarted.Format(time.RFC3339Nano) && previous.sample.Started == s.Started && previous.sample.HWND == hwnd && previous.sample.Signature == signature {
				s.State = previous.sample.State
				s.DraftPresent = previous.sample.DraftPresent
			} else {
				s.classifyScreen(r.Lines)
				if s.Tool == "vibe" && s.AgentPID != 0 {
					s.State, s.DraftPresent = vibeReconcileState(s.State, s.DraftPresent, s.Title, r.Lines, vibeSessionStatus(s.AgentPID, runtimeProcesses))
				}
			}
			desktopID, desktop := previous.sample.DesktopID, previous.sample.Desktop
			if desktopDeferred {
				// The parent retains the last desktop across worker replacements.
				desktopID, desktop = watchLocalWindowDesktop(hwnd, desktops)
			} else if previous.sample.RootStarted != rootStarted.Format(time.RFC3339Nano) || previous.sample.HWND != hwnd || time.Since(previous.desktopRead) >= 5*time.Second {
				if err := step("read.desktop"); err != nil {
					return err
				}
				desktopID, desktop = windowWatchDesktop(manager, hwnd, desktops)
				if desktopID == "" && manager != nil {
					// Explorer restarts invalidate the cached IVirtualDesktopManager
					// COM proxy; recreate it once before marking the desktop unknown.
					if release != nil {
						release()
					}
					manager, release = openWatchDesktopManager()
					desktopID, desktop = windowWatchDesktop(manager, hwnd, desktops)
				}
				if desktopID == "" && previous.sample.RootStarted == rootStarted.Format(time.RFC3339Nano) && previous.sample.HWND == hwnd && previous.sample.DesktopID != "" {
					desktopID, desktop = previous.sample.DesktopID, previous.sample.Desktop
				}
				previous.desktopRead = time.Now()
			}
			if err := step("read.classify"); err != nil {
				return err
			}
			sample := watchSample{Session: s, HWND: hwnd, ConsoleHWND: consoleHWND, Signature: signature, DesktopID: desktopID, Desktop: desktop, Context: watchContext(r.Lines), Owner: feedOwnerMarker(r.Lines), Ask: feedAsk(r.Lines)}
			if os.Getenv("AGENTS_MASTER_SOCKET") != "" || os.Getenv("AGENTS_FEED_TEXT") != "" {
				sample.MasterLines = masterLines(r.Lines)
			}
			if os.Getenv("AGENTS_MASTER_SOCKET") != "" {
				if s.Tool == "vibe" {
					sample.MasterPrompt = vibePermissionKey(r.Lines)
				}
				if s.ReadOnly && strings.Contains(strings.ToLower(s.Name), "codex") {
					sample.MasterCompletion = mirrorCompletion(r.Lines)
				}
			}
			sample.RootStarted = rootStarted.Format(time.RFC3339Nano)
			sample.WindowPID = watchWindowPID(hwnd)
			sample.WindowStarted = startTime(sample.WindowPID).Format(time.RFC3339Nano)
			sample.NamingAgentStarted = startTime(s.AgentPID).Format(time.RFC3339Nano)
			if s.Tool == "claude" || s.Tool == "codex" || s.Tool == "vibe" {
				if previous.sample.AgentPID == s.AgentPID && previous.sample.NamingAgentStarted == sample.NamingAgentStarted && previous.sample.SessionID == s.SessionID && previous.sample.ThreadID == s.ThreadID && previous.sample.Title == s.Title && previous.readAt.Truncate(15*time.Second) == time.Now().Truncate(15*time.Second) {
					sample.Reopen = previous.sample.Reopen
				} else {
					sample.Reopen = captureRecentSession(sample, r.Lines)
				}
			}
			if namingEnabled && time.Since(rootStarted) >= 15*time.Second {
				if previous.sample.RootStarted == sample.RootStarted && previous.sample.AgentPID == sample.AgentPID && previous.sample.NamingAgentStarted == sample.NamingAgentStarted {
					sample.SuggestedName = previous.sample.SuggestedName
				}
				if sample.SuggestedName == "" {
					sample.SuggestedName = watchSuggestName(s, r.Lines)
				}
			}
			watchApplyNameRecordWithProcs(&sample, names, namingEnabled, runtimeProcesses, true)
			if s.Tool != "agy" && s.Tool != "copilot" && previous.sample.RootStarted == rootStarted.Format(time.RFC3339Nano) && previous.sample.Signature == signature && previous.sample.State == s.State && previous.sample.Started == s.Started && previous.sample.HWND == hwnd {
				sample.Phase, sample.Reason, sample.Agents = previous.sample.Phase, previous.sample.Reason, previous.sample.Agents
			} else {
				sample.Phase, sample.Reason = watchPhase(s.Tool, r.Lines, s.State)
				if s.State != "ended" {
					sample.Agents = watchAgentDetails(s.Tool, r.Lines)
				}
			}
			if sample.Phase == "error" || sample.Phase == "blocked" {
				sample.State = "error"
			}
			sample.WorkProcesses = work
			if s.Tool == "codex" {
				sample.PendingQuestions, sample.Working = codexQueuedQuestions(r.Lines)
			}
			if agyRuntimeState(sample.State, work) != sample.State {
				sample.State, sample.Phase, sample.Reason = "busy", "working", "child command active"
			}
			if sample.Agents.Running != nil && *sample.Agents.Running > 0 {
				sample.Working = true
			}
			if sample.Agents.Running != nil && *sample.Agents.Running > 0 && sample.PendingQuestions == 0 && sample.State != "error" && sample.State != "prompt" {
				sample.State = "busy"
				if sample.Phase != "error" {
					sample.Phase = "working"
					sample.Reason = "sub-agents running"
				}
			}
			cache[s.PID] = cachedScreen{sample: sample, desktopRead: previous.desktopRead, readAt: time.Now()}
			batch.Samples = append(batch.Samples, sample)
		}
		batch.Samples = batch.Samples[published:]
		batch.Partial = batch.Error != ""
		if !batch.Partial {
			pruneMissingPIDs(cache, batch.Alive)
			pruneMissingPIDs(cooldowns, batch.Alive)
		}
		batch.ReadingPID = 0
		batch.Stage = "pause"
		batch.Cooldowns = cooldowns
		batch.ScanMillis = time.Since(scanStarted).Milliseconds()
		if err := encoder.Encode(batch); err != nil {
			return err
		}
		deadline.Stop()
		// Two matching stopped samples, two seconds apart, notify within about
		// four seconds while keeping even busy-console polling inexpensive.
		time.Sleep(2 * time.Second)
	}
}

func normalizeWatchStart(v string) string {
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return v
	}
	return t.Format(time.RFC3339)
}

func (a *watchApp) save() []byte {
	if a.master != nil {
		a.master.mu.Lock()
		for pid := range a.master.vibePending {
			e := a.tracker.entries[pid]
			if e == nil || e.Parked || e.Dismissed || !e.Attention || !e.Stopped || e.Sample.PollingMuted {
				delete(a.master.vibePending, pid)
			}
		}
		for pid := range a.master.current {
			e := a.tracker.entries[pid]
			if e == nil || e.Parked || e.Dismissed || !e.Attention || !e.Stopped || e.Sample.PollingMuted {
				delete(a.master.current, pid)
			}
		}
		a.master.mu.Unlock()
	}
	r := watchReceipt{PID: uint32(os.Getpid()), Started: a.started, Updated: time.Now(), Rows: a.tracker.rows(), Sessions: a.tracker.panelRows(), Error: a.problem, ConsoleEvents: a.consoleEvents, Coverage: a.coverage}
	r.BuildCommit = buildCommit
	r.ErrorCode, r.ReaderStage, r.LastReaderError, r.ReaderErrorCounts = a.problemCode, a.readerStage, a.lastReaderError, a.readerErrorCounts
	r.LastConsoleError = a.lastConsoleError
	r.Shortcuts = a.shortcuts
	r.ReaderRestarts, r.ReadingPID, r.LastScanMillis = a.readerRestarts, a.readingPID, a.lastScanMillis
	r.CurrentDesktop = a.currentDesktop()
	r.PanelRows, r.PanelSections = watchPanelLayout(r.Sessions, r.CurrentDesktop, a.desktopList(), a.currentSettings().includedDesktops())
	for _, summary := range r.PanelSections {
		r.PanelSummary = append(r.PanelSummary, summary.Text)
	}
	b, _ := json.MarshalIndent(r, "", "  ")
	if a.output != nil {
		a.output.queueStatus(b)
	}
	return b
}

func (a *watchApp) collect() {
	for {
		select {
		case <-a.stop:
			return
		default:
		}
		err := a.readWorker()
		if err == nil {
			return
		}
		a.mu.Lock()
		a.problem = fmt.Sprint(err)
		failure, ok := err.(*watchReaderError)
		if !ok {
			failure = watchReaderFailure("WR105", "", err)
		}
		a.problemCode = failure.Code
		a.recordReaderError(*failure)
		a.readerRestarts++
		if retryAt := watchDesktopRetry(a.lastReaderError); !retryAt.IsZero() {
			a.desktopRetryAt = retryAt
		} else if pid := watchConsoleTimeout(a.lastReaderError); pid != 0 && a.readingRoot != "" {
			if a.cooldowns == nil {
				a.cooldowns = watchCooldowns{}
			}
			a.cooldowns.deferRead(pid, a.readingRoot, false, time.Now())
			if entry := a.tracker.entries[a.readingPID]; entry != nil {
				entry.unavailable("console timed out; cooling down", time.Now())
			}
		} else {
			a.tracker.unavailable("reader reconnecting; status unavailable", time.Now())
		}
		a.save()
		a.mu.Unlock()
		select {
		case <-a.stop:
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func (a *watchApp) readWorker() (result error) {
	a.mu.Lock()
	a.readerStage = "startup"
	a.mu.Unlock()
	exe, err := os.Executable()
	if err != nil {
		return watchReaderFailure("WR101", "startup", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cooldownData, err := json.Marshal(a.cooldowns)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, exe, "_watch-worker", strconv.FormatUint(uint64(a.readingPID), 10), "--cooldowns-stdin", a.dir, strconv.FormatInt(a.desktopRetryAt.UnixMilli(), 10))
	cmd.Stdin = bytes.NewReader(cooldownData)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.BELOW_NORMAL_PRIORITY_CLASS, HideWindow: true}
	if output, err := os.OpenFile(filepath.Join(a.dir, "watcher.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600); err == nil {
		cmd.Stderr = output
		defer output.Close()
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return watchReaderFailure("WR101", "startup", err)
	}
	if err = cmd.Start(); err != nil {
		return watchReaderFailure("WR101", "startup", err)
	}
	defer func() {
		cancel()
		pipe.Close()
		exitErr := cmd.Wait()
		if failure, ok := result.(*watchReaderError); ok && (failure.Code == "WR105" || failure.Code == "WR106") {
			classified := watchReaderExit(nil, exitErr)
			if classified.Code == "WR104" {
				result = classified
			} else {
				failure.ExitCode = classified.ExitCode
				if failure.ExitCode != nil {
					failure.Detail += fmt.Sprintf(" (exit %d)", *failure.ExitCode)
				}
			}
		}
	}()
	updates := make(chan watchBatch)
	fail := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(pipe)
		scanner.Buffer(make([]byte, 4096), 2<<20)
		for scanner.Scan() {
			var b watchBatch
			if err := json.Unmarshal(scanner.Bytes(), &b); err != nil {
				fail <- watchReaderFailure("WR103", "protocol", fmt.Errorf("invalid reader JSON: %w", err))
				return
			}
			select {
			case updates <- b:
			case <-ctx.Done():
				return
			}
		}
		fail <- watchReaderExit(scanner.Err(), nil)
	}()
	timer := time.NewTimer(watchHeartbeatTimeout)
	defer timer.Stop()
	for {
		select {
		case <-a.stop:
			return nil
		case <-timer.C:
			return watchReaderFailure("WR102", "", fmt.Errorf("read worker heartbeat timed out; restarting"))
		case err := <-fail:
			return err
		case batch := <-updates:
			a.acceptDesktopState(batch)
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(watchHeartbeatTimeout)
			for i := range batch.Samples {
				if batch.Samples[i].State == "ended" {
					continue
				}
				if counts, ok := a.agentRecords.counts(batch.Samples[i].Session); ok {
					batch.Samples[i].Agents = counts
				}
			}
			a.mu.Lock()
			a.problem = batch.Error
			a.readerStage = batch.Stage
			a.problemCode = ""
			if batch.Error != "" {
				a.problemCode = "WR107"
			}
			for _, failure := range batch.Failures {
				a.recordReaderError(failure)
			}
			a.readingPID, a.readingRoot = batch.ReadingPID, batch.ReadingRoot
			if batch.Stage == "pause" {
				a.cooldowns = batch.Cooldowns
			}
			if batch.Partial && len(batch.Samples) == 0 && len(batch.Failures) == 0 && batch.Error == "" {
				// Progress updates only refresh the watchdog and current stage.
				// Avoid disk writes and desktop COM queries for every syscall.
				a.mu.Unlock()
				continue
			}
			if !batch.Partial {
				a.lastScanMillis = batch.ScanMillis
			}
			a.consoleEvents = batch.ConsoleEvents
			settings := a.currentSettings()
			alive := map[uint32]bool{}
			if !batch.Partial {
				for pid, root := range batch.Alive {
					if entry := a.tracker.entries[pid]; entry != nil && entry.Sample.RootStarted == root {
						alive[pid] = true
					}
				}
			}
			for _, s := range batch.Samples {
				restoreWatchDesktop(&s, a.tracker.entries[s.PID])
				lines := s.MasterLines
				s.MasterLines = nil
				alive[s.PID] = true
				a.tracker.observe(s, time.Now())
				if entry := a.tracker.entries[s.PID]; entry.Transition != "" {
					a.queueEvent(entry.Transition, entry.Sample, lines)
				}
				if a.master != nil {
					a.master.observe(*a.tracker.entries[s.PID], lines)
				}
				if a.policyAttempts != nil && a.policyAttempts.ready(s, settings.InterruptPolicyBlock) {
					select {
					case a.policyQueue <- s:
						a.policyAttempts[s.PID] = s.RootStarted
					default: // Retry enqueueing next scan; never block the reader.
					}
				}
			}
			for _, s := range batch.Parked {
				a.tracker.renameParked(s)
			}
			if !batch.Partial {
				for _, gone := range a.tracker.prune(alive) {
					a.queueEvent("ended", gone, nil)
				}
				pruneMissingPIDs(a.policyAttempts, batch.Alive)
				if a.master != nil && batch.Error == "" {
					a.master.mu.Lock()
					a.master.liveRoots = batch.Alive
					pruneMissingPIDs(a.master.mirrors, batch.Alive)
					a.master.ready = true
					a.master.mu.Unlock()
				}
			}
			for _, pid := range batch.Unavailable {
				if entry := a.tracker.entries[pid]; entry != nil && entry.Sample.RootStarted == batch.Alive[pid] {
					entry.unavailable("console read unavailable; retrying", time.Now())
				}
			}
			a.coverage = map[string]map[string]int{}
			for _, entry := range a.tracker.entries {
				s := entry.Sample
				if a.coverage[s.Tool] == nil {
					a.coverage[s.Tool] = map[string]int{}
				}
				a.coverage[s.Tool][s.State]++
			}
			a.save()
			a.mu.Unlock()
		}
	}
}

func watchParkedSamples(dir string, owner int) map[uint32]watchSample {
	var receipt struct {
		PID      int          `json:"pid"`
		Sessions []watchEntry `json:"sessions"`
	}
	b, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err != nil || json.Unmarshal(b, &receipt) != nil || receipt.PID != owner {
		return nil
	}
	parked := make(map[uint32]watchSample)
	for _, row := range receipt.Sessions {
		if row.Parked {
			parked[row.Sample.PID] = row.Sample
		}
	}
	return parked
}

// watchParkedIdentity refreshes what a parked row is called without attaching
// to its console. A Terminal window's caption belongs to its active tab, so
// only a console that owns its window can take the title from there.
func watchParkedIdentity(saved watchSample, live Session, title string, names map[string]watchNameRecord, namingEnabled bool) watchSample {
	captionRead := false
	if title != "" && saved.HWND != 0 && saved.HWND == saved.ConsoleHWND {
		saved.Title = title
		captionRead = true
	}
	saved.Name, saved.FullName, saved.NameWarning = live.Name, live.FullName, live.NameWarning
	watchApplyNameRecordWithProcs(&saved, names, namingEnabled, nil, captionRead)
	return saved
}

func watchReason(state string) string {
	if state == "busy" {
		return "working"
	}
	if state == "error" {
		return "error"
	}
	if state == "prompt" {
		return "needs input"
	}
	return "finished"
}

type flashInfo struct {
	Size    uint32
	HWND    uintptr
	Flags   uint32
	Count   uint32
	Timeout uint32
}

func watchFlash(hwnd uintptr, on bool) {
	flags := uint32(0)
	if on {
		flags = 2 | 12
	} // taskbar only; until foreground
	f := flashInfo{HWND: hwnd, Flags: flags}
	f.Size = uint32(unsafe.Sizeof(f))
	procFlashWindowEx.Call(uintptr(unsafe.Pointer(&f)))
}
