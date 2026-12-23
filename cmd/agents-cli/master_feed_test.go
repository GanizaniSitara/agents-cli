//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMasterSelectionAndSubscriptionIdentity(t *testing.T) {
	lines := masterLines([]string{"❯ 1. Yes", "  2. No", "› input text", "❯ ", "› 12) Continue"})
	if strings.Join(lines, "|") != "❯ 1. Yes|2. No|› 12) Continue" {
		t.Fatal(lines)
	}
	for _, test := range []struct {
		s       Session
		allowed bool
	}{
		{Session{Tool: "codex", ThreadID: "MASTER"}, false}, {Session{Tool: "codex", SessionID: "master"}, false},
		{Session{Tool: "codex"}, false}, {Session{Tool: "codex", ThreadID: "worker"}, true}, {Session{Tool: "claude"}, true},
	} {
		if subscriptionAllows(watchSample{Session: test.s}, "master") != test.allowed {
			t.Fatal(test)
		}
	}
}

func TestMasterSubscriptionReconnect(t *testing.T) {
	dir := t.TempDir()
	cfg := subscriptionConfig{Thread: "master", Binary: "codex.exe", Generation: 1}
	if err := subscriptionWrite(filepath.Join(dir, "master-subscription.json"), cfg); err != nil {
		t.Fatal(err)
	}
	var sent []uint64
	wake := func(_ subscriptionConfig, e masterEvent) (bool, error) { sent = append(sent, e.ID); return true, nil }
	feed := newMasterFeed()
	add := func(pid uint32, thread string) {
		feed.observe(watchEntry{Attention: true, Stopped: true, Sample: watchSample{Session: Session{Tool: "codex", ThreadID: thread, PID: pid}}}, []string{"❯ 1. Yes"})
	}
	add(1, "old")
	start := func(stamp string) func() {
		a := watchApp{dir: dir, master: feed, started: stamp, stop: make(chan struct{})}
		done := make(chan struct{})
		go func() { defer close(done); a.runMasterSubscription(5*time.Millisecond, wake) }()
		return func() { close(a.stop); <-done }
	}
	stateAt := func(stamp string, cursor uint64, delivered int) {
		t.Helper()
		var s subscriptionState
		for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
			if subscriptionRead(filepath.Join(dir, "master-subscription-state.json"), &s) == nil && s.Started == stamp && s.Cursor == cursor && s.Delivered == delivered {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("cursor %d deliveries %d, got %+v", cursor, delivered, s)
	}
	feed.ready = true
	stop := start("first")
	stateAt("first", 1, 0)
	add(2, "master")
	add(3, "worker")
	stateAt("first", 3, 1)
	stop()
	add(4, "while-disconnected")
	stop = start("first")
	stateAt("first", 4, 2)
	stop()
	feed = newMasterFeed()
	feed.next = 100
	add(3, "worker")
	add(4, "while-disconnected")
	add(5, "appeared-during-restart")
	feed.ready = true
	stop = start("second")
	stateAt("second", 103, 3)
	m := watchEntry{Stopped: true, Attention: true, Sample: watchSample{Session: Session{PID: 17, ReadOnly: true, Tool: "other", State: "idle", Name: "Mac Codex (view)"}, RootStarted: "fixture"}}
	feed.observe(m, nil)
	stateAt("second", 104, 3)
	m.Sample.MasterCompletion = "Worked for 1m • 08:32"
	feed.observe(m, nil)
	stateAt("second", 105, 4)
	feed.forget(17)
	feed.observe(m, nil)
	stateAt("second", 106, 4)
	m.Sample.MasterCompletion = "Worked for 2m • 08:36"
	feed.observe(m, nil)
	stateAt("second", 107, 5)
	stop()
	if len(sent) != 5 || sent[0] != 3 || sent[1] != 4 || sent[2] != 103 || sent[3] != 105 || sent[4] != 107 {
		t.Fatal(sent)
	}
}

func TestMasterListenReplacesStaleSocket(t *testing.T) {
	socket := filepath.Join(privateMasterTestDirectory(t), "m.sock")
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := masterListen(socket, newMasterFeed(), func(masterRequest) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := masterListen(socket, newMasterFeed(), func(masterRequest) error { return nil }); err == nil {
		t.Fatal("second listener replaced a live socket")
	}
}

func TestMasterTransportCLI(t *testing.T) {
	bin := os.Getenv("MASTER_SMOKE_EXE")
	if bin == "" {
		t.Skip("set MASTER_SMOKE_EXE to the isolated CLI binary")
	}
	socket := filepath.Join(privateMasterTestDirectory(t), "m.sock")
	app := &watchApp{master: newMasterFeed(), tracker: newWatchTracker(time.Second)}
	var sent string
	fakeSend := func(s watchSample, text string) error { sent = text; return nil }
	l, err := masterListen(socket, app.master, func(q masterRequest) error { return app.masterDispatch(q, fakeSend) })
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	run := func(input string, args ...string) (masterResponse, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, append([]string{"master"}, args...)...)
		cmd.Env = append(os.Environ(), "AGENTS_MASTER_SOCKET="+socket)
		cmd.Stdin = strings.NewReader(input)
		b, err := cmd.Output()
		var response masterResponse
		if err == nil {
			err = json.Unmarshal(b, &response)
		}
		return response, err
	}
	add := func(pid uint32, mirror bool) {
		e := &watchEntry{Attention: true, Stopped: true, Sample: watchSample{Session: Session{PID: pid, ReadOnly: mirror, Tool: "codex"}, RootStarted: "fixture"}}
		app.tracker.entries[pid] = e
		app.master.observe(*e, []string{"Question from fixture", "› ignored"})
	}
	add(11, false)
	r, err := run("", "wait", "0")
	if err != nil || r.Event == nil || r.Event.ID != 1 {
		t.Fatal(r, err)
	}
	r, err = run("", "context", "11", "1")
	if err != nil || len(r.Lines) != 1 {
		t.Fatal(r, err)
	}
	app.tracker.entries[11].Parked = true
	if _, err = run("fake", "reply", "11", "1"); err == nil {
		t.Fatal("parked reply accepted")
	}
	add(12, true)
	r, err = run("", "wait", "1")
	if err != nil || r.Event == nil || !r.Event.ReadOnly {
		t.Fatal(r, err)
	}
	if _, err = run("fake", "reply", "12", "2"); err == nil {
		t.Fatal("mirror reply accepted")
	}
	add(13, false)
	r, err = run("fake", "reply", "13", "3")
	if err != nil || !r.Sent || sent != "fake" {
		t.Fatal(r, err)
	}
	if _, err = run("repeat", "reply", "13", "3"); err == nil {
		t.Fatal("duplicate reply accepted")
	}
}

func TestOfflineMasterFeed(t *testing.T) {
	f := newMasterFeed()
	e := watchEntry{Stopped: true, Attention: true, Sample: watchSample{Session: Session{PID: 1}, RootStarted: "first"}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	f.observe(e, []string{"one", "two", "three", "four", "five", "› Ask Codex to do anything"})
	a, err := f.wait(ctx, 0)
	if err != nil || len(a.Lines) != 4 || a.Lines[0] != "two" {
		t.Fatal(a, err)
	}
	f.observe(e, []string{"cached context"})
	lines, err := f.more(1, a.ID)
	if err != nil || len(lines) != 1 || lines[0] != "cached context" {
		t.Fatal(lines, err)
	}
	quiet, stop := context.WithTimeout(ctx, 15*time.Millisecond)
	defer stop()
	if _, err = f.wait(quiet, a.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("duplicate event", err)
	}
	e.Parked = true
	f.observe(e, nil)
	if err = f.claim(1, a.ID, acceptMasterStop); err == nil {
		t.Fatal("parked reply")
	}
	e.Parked = false
	e.Sample.ReadOnly = true
	e.Sample.PID = 2
	f.observe(e, []string{"mirror question"})
	b, err := f.wait(ctx, a.ID)
	if err != nil || !b.ReadOnly || b.Session.PID != 2 {
		t.Fatal(b, err)
	}
	if err = f.claim(2, b.ID, acceptMasterStop); err == nil {
		t.Fatal("mirror reply")
	}
	e.Sample.ReadOnly = false
	e.Sample.PID = 3
	f.observe(e, nil)
	c, err := f.wait(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.claim(3, c.ID, acceptMasterStop); err != nil {
		t.Fatal(err)
	}
	if err = f.claim(3, c.ID, acceptMasterStop); err == nil {
		t.Fatal("duplicate reply")
	}
	for _, reason := range []string{"resumed", "muted", "resolved", "replaced", "removed"} {
		e.Sample.PID++
		f.observe(e, nil)
		old := f.next
		changed := e
		switch reason {
		case "resumed":
			changed.Stopped = false
		case "muted":
			changed.Sample.PollingMuted = true
		case "resolved":
			changed.Attention = false
		case "replaced":
			changed.Sample.RootStarted = "replacement"
		}
		if reason == "removed" {
			f.forget(e.Sample.PID)
		} else {
			f.observe(changed, nil)
		}
		if err = f.claim(e.Sample.PID, old, acceptMasterStop); err == nil {
			t.Fatal(reason)
		}
	}
}

func TestFinishedStopSurvivesUnavailableReads(t *testing.T) {
	w, f := newWatchTracker(time.Second), newMasterFeed()
	now := time.Now()
	s := watchSample{Session: Session{PID: 1, State: "busy"}}
	observe := func(sample watchSample) bool {
		now = now.Add(time.Second)
		wake := w.observe(sample, now)
		f.observe(*w.entries[1], nil)
		return wake
	}
	observe(s)
	s.State, s.Phase = "idle", "finished"
	observe(s)
	if !observe(s) {
		t.Fatal("missing completion")
	}
	stop, since := f.current[1], w.entries[1].Since
	for i := 0; i < 3; i++ {
		w.unavailable("reader reconnecting", now)
		if observe(watchUnavailableSample(s, "retrying")) || f.current[1] != stop {
			t.Fatal("unavailable read changed stop")
		}
	}
	s.Phase = "idle"
	if observe(s) || !w.entries[1].Attention || !w.entries[1].Stopped || w.entries[1].Since != since || stop == nil || f.current[1] != stop || f.next != 1 {
		t.Fatal("lost or repeated completion")
	}
}

func TestDiscoveredAdoptedLaunchCannotBeClaimed(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AGENTS_CLI_TASKS_DIR", dir)
	t.Setenv("APPDATA", dir)
	pid := uint32(os.Getpid())
	key := strconv.Itoa(os.Getpid())
	record, err := json.Marshal(launchInfo{PID: json.Number(key), Tool: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "mirror.launch-info.json"), record, 0600); err != nil {
		t.Fatal(err)
	}
	if err = writeAdopted(map[string]adopted{key: {Name: "mirror"}}); err != nil {
		t.Fatal(err)
	}
	sessions, _, err := discover(discoverOpts{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sessions {
		if s.PID != pid {
			continue
		}
		if s.Source != "launch-info+adopted" || s.Tool != "claude" {
			t.Fatalf("unexpected discovery: %+v", s)
		}
		f := newMasterFeed()
		f.observe(watchEntry{Stopped: true, Attention: true, Sample: watchSample{Session: s}}, nil)
		if err := f.claim(pid, f.next, acceptMasterStop); err == nil || err.Error() != "read-only mirror" {
			t.Fatalf("claim: %v", err)
		}
		return
	}
	t.Fatal("fixture session missing")
}

func acceptMasterStop(watchSample) error { return nil }

func TestMasterPreflightRejectionKeepsStop(t *testing.T) {
	a := watchApp{tracker: newWatchTracker(time.Second), master: newMasterFeed()}
	e := &watchEntry{Stopped: true, Attention: true, Sample: watchSample{Session: Session{PID: 42}, Phase: "waiting"}}
	a.tracker.entries[42] = e
	a.master.observe(*e, nil)
	q := masterRequest{PID: 42, ID: a.master.next, Text: "reply"}
	e.Sample.Phase = "working"
	if err := a.masterDispatch(q, func(watchSample, string) error { t.Fatal("changed tracker reached transport"); return nil }); err == nil {
		t.Fatal("changed tracker accepted")
	}
	e.Sample.Phase = "waiting"
	reject := errors.New("target changed since stop")
	if err := a.masterDispatch(q, func(watchSample, string) error { return reject }); err != reject {
		t.Fatal(err)
	}
	if err := a.masterDispatch(q, func(watchSample, string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := a.masterDispatch(q, func(watchSample, string) error { t.Fatal("delivered twice"); return nil }); err == nil {
		t.Fatal("duplicate claim")
	}
}

func TestWakeRetryBeforeStartOnly(t *testing.T) {
	dir := t.TempDir()
	cfg := subscriptionConfig{Thread: "master", Binary: "codex.exe", Generation: 1}
	if err := subscriptionWrite(filepath.Join(dir, "master-subscription.json"), cfg); err != nil {
		t.Fatal(err)
	}
	feed := newMasterFeed()
	feed.ready = true
	a := watchApp{dir: dir, master: feed, started: "fixture", stop: make(chan struct{})}
	times := make(chan time.Time, 8)
	done := make(chan struct{})
	const interval = 10 * time.Millisecond
	go func() {
		defer close(done)
		attempts := 0
		a.runMasterSubscription(interval, func(_ subscriptionConfig, ev masterEvent) (bool, error) {
			attempts++
			times <- time.Now()
			if attempts <= 3 {
				return false, wakeNotStarted{errors.New("probe failed")}
			}
			return false, errors.New("queue exited after start")
		})
	}()
	defer func() { close(a.stop); <-done }()
	path := filepath.Join(dir, "master-subscription-state.json")
	var state subscriptionState
	for until := time.Now().Add(2 * time.Second); subscriptionRead(path, &state) != nil; {
		if time.Now().After(until) {
			t.Fatal("subscription did not attach")
		}
		time.Sleep(interval)
	}
	feed.observe(watchEntry{Sample: watchSample{Session: Session{PID: 1, Tool: "claude"}}, Stopped: true, Attention: true}, nil)
	var previous time.Time
	for i := 0; i < 4; i++ {
		select {
		case at := <-times:
			if i > 0 && at.Sub(previous) < interval*time.Duration(1<<(i-1)) {
				t.Fatalf("retry %d too soon", i)
			}
			previous = at
		case <-time.After(2 * time.Second):
			t.Fatal("missing attempt", i)
		}
	}
	select {
	case <-times:
		t.Fatal("ambiguous delivery retried")
	case <-time.After(10 * interval):
	}
	if err := subscriptionRead(path, &state); err != nil || state.Cursor != 1 || state.Delivered != 0 || len(state.DeliveredStops) != 1 {
		t.Fatal(state, err)
	}
	var pre wakeNotStarted
	for _, path := range []string{"relative", filepath.Join(dir, "codex.exe")} {
		if _, err := queueMasterWake(subscriptionConfig{Binary: path, Thread: "worker"}, masterEvent{}); !errors.As(err, &pre) {
			t.Fatalf("preflight error: %v", err)
		}
	}
}

func TestMasterQueueProfileAndCapability(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("USERPROFILE", dir)
	t.Setenv("CODEX_HOME", filepath.Join(dir, ".codex"))
	const thread = "01234567-1234-1234-1234-123456789abc"
	home := filepath.Join(dir, ".codex-second")
	day := filepath.Join(home, "sessions", "2026", "11", "21")
	if err := os.MkdirAll(day, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(day, "rollout-day-"+thread+".jsonl"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := masterHome(thread)
	if err != nil || got != home {
		t.Fatal(got, err)
	}
	cfg := subscriptionConfig{Home: got, Binary: "codex.exe", Thread: thread}
	cmd := masterQueueCommand(context.Background(), cfg, "queue", "--thread", thread)
	if cmd.Env[len(cmd.Env)-1] != "CODEX_HOME="+home {
		t.Fatal("profile missing from child environment")
	}
	var cache queueCapabilities
	bin := filepath.Join(dir, "codex.exe")
	if err := os.WriteFile(bin, nil, 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	probe := func() ([]byte, error) { calls++; return []byte("  -r, --resume  Resume thread\n"), nil }
	for i := 0; i < 2; i++ {
		if yes, err := cache.resume(bin, probe); !yes || err != nil {
			t.Fatal(yes, err)
		}
	}
	if calls != 1 {
		t.Fatal("repeated probe")
	}
	stamp := time.Now().Add(time.Minute)
	if err := os.Chtimes(bin, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if yes, err := cache.resume(bin, func() ([]byte, error) { return []byte(" see --resume elsewhere"), nil }); yes || err != nil {
		t.Fatal("stale capability", err)
	}
}

func TestMasterWakeWaitDeadline(t *testing.T) {
	socket := filepath.Join(privateMasterTestDirectory(t), "m.sock")
	t.Setenv("AGENTS_MASTER_SOCKET", socket)
	feed := newMasterFeed()
	listener, err := masterListen(socket, feed, func(masterRequest) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if _, err = masterExchange(masterRequest{Op: "wait"}, 30*time.Millisecond); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("idle wake: %v", err)
	}
	feed.observe(watchEntry{Stopped: true, Attention: true, Sample: watchSample{Session: Session{PID: 7}}}, nil)
	got, err := masterExchange(masterRequest{Op: "wait"}, time.Second)
	if err != nil || got.Event == nil || got.Event.Session.PID != 7 {
		t.Fatal(got, err)
	}
}

func TestMasterSubscribeSerializesConflictingTargets(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("USERPROFILE", dir)
	t.Setenv("CODEX_HOME", dir)
	path := filepath.Join(dir, "master-subscription.json")
	type result struct {
		cfg subscriptionConfig
		err error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, thread := range []string{"first", "second"} {
		go func() {
			<-start
			cfg, err := updateMasterSubscription(path, "codex.exe", thread)
			results <- result{cfg, err}
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a.err != nil {
		a, b = b, a
	}
	if a.err != nil || b.err == nil || !strings.Contains(b.err.Error(), "unsubscribe") {
		t.Fatalf("conflicting subscriptions: %v, %v", a, b)
	}
	var onDisk subscriptionConfig
	if err := subscriptionRead(path, &onDisk); err != nil || onDisk != a.cfg {
		t.Fatal(onDisk, err)
	}
	again, err := updateMasterSubscription(path, a.cfg.Binary, a.cfg.Thread)
	if err != nil || again.Generation != a.cfg.Generation {
		t.Fatal(again, err)
	}
}
