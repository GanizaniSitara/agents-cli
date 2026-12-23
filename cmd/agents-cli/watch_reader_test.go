//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestWatchForegroundSubmissionBypassesScreenCache(t *testing.T) {
	if watchScreenCacheLifetime(10, 10) != 0 {
		t.Fatal("focused session can retain stale waiting state after submission")
	}
	for _, pair := range [][2]uintptr{{10, 20}, {10, 0}, {0, 0}} {
		if ttl := watchScreenCacheLifetime(pair[0], pair[1]); ttl <= 0 || ttl > 3*time.Second {
			t.Fatal("background or unknown window lost its bounded cache")
		}
	}
}

func TestWatchDirtyEventsMatchBothWindowIdentities(t *testing.T) {
	sample := watchSample{HWND: 100, ConsoleHWND: 200}
	for _, hwnd := range []uintptr{100, 200} {
		if !watchScreenDirty(sample, map[uintptr]bool{hwnd: true}) {
			t.Fatalf("event on HWND %d did not invalidate tab", hwnd)
		}
	}
	if watchScreenDirty(sample, map[uintptr]bool{300: true}) {
		t.Fatal("unrelated tab invalidated cache")
	}
}

func TestSubmissionIgnoresQuotedTranscriptOutsideCursor(t *testing.T) {
	lines := []string{"> run the task", "Thinking about run the task", "output", "› "}
	if hasUnsubmittedInput("run the task", lines, 3) || hasUnsubmittedInput("run the task", lines, -1) {
		t.Fatal("quoted transcript treated as input")
	}
	lines[3] = "› run the task"
	if !hasUnsubmittedInput("run the task", lines, 3) {
		t.Fatal("cursor draft missed")
	}
	for _, line := range []string{"Thinking about the result", "Working (from an example)", "The spinner was ⠋ yesterday"} {
		if spinnerRe.MatchString(line) {
			t.Fatalf("transcript matched busy marker: %q", line)
		}
	}
	if !spinnerRe.MatchString("⠋ Thinking") || !spinnerRe.MatchString("esc to interrupt") {
		t.Fatal("active marker missed")
	}
}

func TestWatchFocusedReadPrecedesBackgroundWithoutReorderingRest(t *testing.T) {
	sessions := []Session{{PID: 1}, {PID: 2}, {PID: 3}, {PID: 4}}
	ordered := watchPreferRead(sessions, 3)
	for i, pid := range []uint32{3, 1, 2, 4} {
		if ordered[i].PID != pid {
			t.Fatalf("read order: %+v", ordered)
		}
	}
	if sessions[0].PID != 1 || sessions[2].PID != 3 {
		t.Fatal("changed discovery order in place")
	}
	for _, pid := range []uint32{0, 99} {
		for i, s := range watchPreferRead(sessions, pid) {
			if s.PID != sessions[i].PID {
				t.Fatal("unknown foreground disturbed fairness")
			}
		}
	}
}

func TestWatchReadTimeoutCooldownIsPerConsoleAndBounded(t *testing.T) {
	now := time.Now()
	c := watchCooldowns{}
	c.deferRead(10, "a", false, now)
	c.deferRead(11, "b", false, now.Add(time.Second))
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var restarted watchCooldowns
	if err = json.Unmarshal(raw, &restarted); err != nil {
		t.Fatal(err)
	}
	if !restarted.active(10, "a", now) || !restarted.active(11, "b", now) || restarted.active(12, "c", now) {
		t.Fatal(restarted)
	}
	if restarted.active(10, "a", now.Add(30*time.Second)) || !restarted.active(11, "b", now.Add(30*time.Second)) {
		t.Fatal("deadlines changed on restart")
	}
	for _, delay := range []time.Duration{30, 60, 120, 240, 300, 300} {
		if got := c.deferRead(12, "c", true, now); got.Until.Sub(now) != delay*time.Second {
			t.Fatal(got)
		}
	}
	if c.active(12, "replacement", now) {
		t.Fatal("reused PID inherited backoff")
	}
}

// Ten slow synthetic reads exceed the former whole-scan four-second limit.
// This child never discovers, attaches to, or writes to a real console.
func watchSlowScanFixture() int {
	deadline := time.AfterFunc(watchReadDeadline, func() { os.Exit(12) })
	defer deadline.Stop()
	encoder := json.NewEncoder(os.Stdout)
	batch := watchBatch{Alive: map[uint32]string{}}
	published := 0
	for i := 1; i <= 10; i++ {
		if watchPublishProgress(batch, &published, encoder.Encode, deadline.Reset) != nil {
			return 13
		}
		time.Sleep(500 * time.Millisecond)
		pid := uint32(i)
		batch.Alive[pid] = "fixture"
		batch.Samples = append(batch.Samples, watchSample{Session: Session{PID: pid, Tool: "copilot", State: "busy", Started: "fixture"}, HWND: uintptr(i), RootStarted: "fixture", Phase: "working"})
	}
	batch.Alive[88] = "fixture"
	batch.Alive[77] = "replacement"
	batch.Unavailable = []uint32{88, 77}
	batch.Samples = batch.Samples[published:]
	if encoder.Encode(batch) != nil {
		return 14
	}
	return 0
}

func TestWatchSlowProgressingScanKeepsRows(t *testing.T) {
	t.Setenv("AGENTS_CLI_TEST_WATCH_STREAM", "1")
	a := &watchApp{stop: make(chan struct{}), dir: t.TempDir(), tracker: newWatchTracker(time.Second)}
	a.tracker.observe(watchSample{Session: Session{PID: 99, State: "busy"}, HWND: 99}, time.Now())
	a.tracker.observe(watchSample{Session: Session{PID: 88, State: "busy"}, RootStarted: "fixture", HWND: 88}, time.Now())
	a.tracker.observe(watchSample{Session: Session{PID: 77, State: "busy"}, RootStarted: "old", HWND: 77}, time.Now())
	done := make(chan error, 1)
	go func() { done <- a.readWorker() }()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	seenPartial := false
	for {
		select {
		case err := <-done:
			if err == nil || strings.Contains(err.Error(), "heartbeat timed out") {
				t.Fatalf("progress was lost: %v", err)
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			if !seenPartial || len(a.tracker.entries) != 11 || a.tracker.entries[99] != nil || a.tracker.entries[77] != nil {
				t.Fatalf("incomplete scan handling: partial=%v rows=%d", seenPartial, len(a.tracker.entries))
			}
			if e := a.tracker.entries[88]; e == nil || e.Sample.State != "unknown" || e.Sample.HWND != 88 {
				t.Fatal("live unread console disappeared or claimed an agent error")
			}
			for pid := uint32(1); pid <= 10; pid++ {
				if e := a.tracker.entries[pid]; e == nil || e.Sample.State != "busy" {
					t.Fatalf("lost Copilot row %d", pid)
				}
			}
			return
		case <-tick.C:
			a.mu.Lock()
			if a.tracker.entries[1] != nil && a.tracker.entries[10] == nil {
				seenPartial = true
				if a.tracker.entries[99] == nil {
					a.mu.Unlock()
					t.Fatal("partial scan pruned an unread session")
				}
			}
			a.mu.Unlock()
		case <-timer.C:
			close(a.stop)
			<-done
			t.Fatal("bounded slow-scan fixture did not finish")
		}
	}
}

func TestWatchProgressDoesNotRepeatObservations(t *testing.T) {
	batch := watchBatch{}
	published, resets, received := 0, 0, 0
	encode := func(value any) error {
		b := value.(watchBatch)
		if !b.Partial || b.Alive != nil {
			t.Fatal("progress pretends to be a complete census")
		}
		received += len(b.Samples)
		return nil
	}
	reset := func(d time.Duration) bool {
		if d != watchReadDeadline {
			t.Fatal(d)
		}
		resets++
		return true
	}
	for i := 0; i < 10; i++ {
		if err := watchPublishProgress(batch, &published, encode, reset); err != nil {
			t.Fatal(err)
		}
		batch.Samples = append(batch.Samples, watchSample{})
	}
	received += len(batch.Samples[published:])
	if received != 10 || resets != 10 {
		t.Fatalf("duplicate/missing reads: %d, resets %d", received, resets)
	}
	oldPublished := published
	if err := watchPublishProgress(batch, &published, func(any) error { return fmt.Errorf("pipe closed") }, reset); err == nil || published != oldPublished || resets != 10 {
		t.Fatal("failed publish reset watchdog or dropped samples")
	}
}

func TestWatchReaderFailureRetainsIdentityWithoutFalseState(t *testing.T) {
	w := newWatchTracker(time.Second)
	now := time.Now()
	for pid := uint32(1); pid <= 10; pid++ {
		s := watchSample{Session: Session{PID: pid, State: "busy", Started: "root"}, RootStarted: "root", HWND: uintptr(pid), PendingQuestions: 1, Working: true, Agents: watchAgents{Running: agentNumber("2")}}
		w.observe(s, now)
	}
	w.entries[3].Parked, w.entries[4].Dismissed = true, true
	w.unavailable("reader reconnecting", now.Add(time.Second))
	if len(w.entries) != 10 {
		t.Fatal("reader failure removed sessions")
	}
	for pid, e := range w.entries {
		if e.Sample.PID != pid || e.Sample.RootStarted != "root" || e.Sample.HWND != uintptr(pid) {
			t.Fatal("identity lost")
		}
		if e.Sample.State != "unknown" || e.Sample.Phase != "unknown" || !e.Stopped || !e.Attention || e.Sample.Working || e.Sample.PendingQuestions != 0 || e.Sample.Agents.Running != nil {
			t.Fatalf("unavailable reader claims live status: %+v", e)
		}
	}
	if !w.entries[3].Parked || !w.entries[4].Dismissed {
		t.Fatal("reader failure reset owner choices")
	}
	w.observe(watchSample{Session: Session{PID: 1, State: "busy", Started: "root"}, RootStarted: "root", HWND: 1}, now.Add(2*time.Second))
	if w.entries[1].Sample.State != "busy" {
		t.Fatal("fresh read did not recover")
	}
}

func TestWatchRestartSkipsHungConsoleWithoutDroppingSessions(t *testing.T) {
	sessions := []Session{{PID: 1}, {PID: 2}, {PID: 3}, {PID: 4}}
	ordered := watchReadOrder(sessions, 2)
	for i, pid := range []uint32{3, 4, 1, 2} {
		if ordered[i].PID != pid {
			t.Fatalf("restart order %v", ordered)
		}
	}
	if sessions[0].PID != 1 || sessions[1].PID != 2 {
		t.Fatal("discovery list was mutated")
	}
	for _, absentOrLast := range []uint32{0, 4, 99} {
		ordered = watchReadOrder(sessions, absentOrLast)
		if len(ordered) != 4 || ordered[0].PID != 1 {
			t.Fatal("missing/last cursor lost sessions")
		}
	}
}

func TestReaderCooldownAndDesktopRecovery(t *testing.T) {
	for _, stage := range []string{"read.attach", "read.title", "read.open", "read.bounds", "read.screen", "read", "read.runtime", "read.window", "read.desktop", "desktop", "read.classify", "discovery"} {
		now := time.Now()
		e := &watchReaderError{Code: "WR104", Stage: stage, PID: 17, Time: now}
		retry := watchDesktopRetry(e)
		if stage == "read.desktop" || stage == "desktop" {
			if retry.Sub(now) != 30*time.Second {
				t.Fatalf("%s: desktop breaker %v", stage, retry)
			}
		} else if !retry.IsZero() {
			t.Fatal("unrelated failure suppressed desktop", stage)
		}
		got := watchConsoleTimeout(e)
		want := map[string]uint32{"read.attach": 17, "read.title": 17, "read.open": 17, "read.bounds": 17, "read.screen": 17}[stage]
		if got != want {
			t.Errorf("%s: %d", stage, got)
		}
	}
	old := watchEntry{Sample: watchSample{RootStarted: "first", HWND: 42, Desktop: "Desktop 2", DesktopID: "two"}}
	s := watchSample{RootStarted: "first", HWND: 42}
	restoreWatchDesktop(&s, &old)
	if s.DesktopID != "two" || s.Desktop != "Desktop 2" {
		t.Fatal(s)
	}
	s.RootStarted, s.Desktop, s.DesktopID = "new", "", ""
	restoreWatchDesktop(&s, &old)
	if s.DesktopID != "" {
		t.Fatal("inherited reused PID's desktop")
	}
}

func TestDiscoveryProgressBeforeEachCommandRead(t *testing.T) {
	m := procMap{11: {PID: 11, Name: "node.exe"}, 12: {PID: 12, Name: "cmd.exe"}, 13: {PID: 13, Name: "unrelated.exe"}}
	seen := map[uint32]int{}
	err := m.fillCmd(func(pid uint32) error { seen[pid]++; return nil })
	if err != nil || seen[11] != 1 || seen[12] != 1 || len(seen) != 2 {
		t.Fatal(seen, err)
	}
	stop := fmt.Errorf("closed progress pipe")
	for _, p := range m {
		p.Cmd = "unread"
	}
	if err = m.fillCmd(func(uint32) error { return stop }); err != stop {
		t.Fatal(err)
	}
	for _, p := range m {
		if p.Cmd != "unread" {
			t.Fatal("continued after progress failure")
		}
	}
}

func TestPruneWatcherPIDCaches(t *testing.T) {
	alive := map[uint32]string{2: "live"}
	screens := map[uint32]watchSample{1: {}, 2: {RootStarted: "live"}}
	policy := watchPolicyAttempts{1: "gone", 2: "live"}
	mirrors := map[uint32]completedMirror{1: {"gone", "old"}, 2: {"live", "keep"}}
	pruneMissingPIDs(screens, alive)
	pruneMissingPIDs(policy, alive)
	pruneMissingPIDs(mirrors, alive)
	if len(screens) != 1 || screens[2].RootStarted != "live" || len(policy) != 1 || policy[2] != "live" || len(mirrors) != 1 || mirrors[2].marker != "keep" {
		t.Fatal(screens, policy, mirrors)
	}
}
func TestWatchFailurePublishedBeforeScanCompletion(t *testing.T) {
	var received watchBatch
	err := watchPublishFailure(watchBatch{Stage: "read.screen", ReadingPID: 42, ReadingRoot: "root"}, watchReaderError{Code: "WR108", PID: 42}, func(v any) error {
		received = v.(watchBatch)
		return nil
	})
	if err != nil || !received.Partial || received.ReadingPID != 42 || received.ReadingRoot != "root" || len(received.Failures) != 1 || received.Failures[0].Code != "WR108" {
		t.Fatalf("failure lost before final scan: %+v, %v", received, err)
	}
	if watchPublishFailure(watchBatch{}, watchReaderError{}, func(any) error { return fmt.Errorf("closed") }) == nil {
		t.Fatal("publication error ignored")
	}
}
