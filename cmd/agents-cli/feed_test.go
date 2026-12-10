package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFeedTransitionsIncludeParkedSessions(t *testing.T) {
	w := newWatchTracker(0)
	now := time.Now()
	busy := watchSample{Session: Session{PID: 7, State: "busy"}, HWND: 1, Signature: "a"}
	idle := watchSample{Session: Session{PID: 7, State: "idle"}, HWND: 1, Signature: "b"}
	w.observe(busy, now)
	if got := w.entries[7].Transition; got != "" {
		t.Fatalf("first busy sample is not a transition: %q", got)
	}
	w.observe(idle, now)
	w.observe(idle, now)
	if got := w.entries[7].Transition; got != "stopped" {
		t.Fatalf("busy -> stable idle: got %q", got)
	}
	w.observe(idle, now)
	if got := w.entries[7].Transition; got != "" {
		t.Fatalf("repeat idle sample repeated the event: %q", got)
	}
	w.entries[7].Parked = true
	if w.observe(busy, now) {
		t.Fatal("parked session notified")
	}
	if got := w.entries[7].Transition; got != "working" {
		t.Fatalf("stopped -> busy: got %q", got)
	}
	w.observe(idle, now)
	if notify := w.observe(idle, now); notify {
		t.Fatal("parked session notified")
	}
	if got := w.entries[7].Transition; got != "stopped" {
		t.Fatalf("parked session lost its stop event: %q", got)
	}
}

func TestFeedPruneReportsEndedSessions(t *testing.T) {
	w := newWatchTracker(0)
	w.observe(watchSample{Session: Session{PID: 1, Name: "keep", State: "idle"}, HWND: 1}, time.Now())
	w.observe(watchSample{Session: Session{PID: 2, Name: "gone", State: "idle"}, HWND: 2}, time.Now())
	gone := w.prune(map[uint32]bool{1: true})
	if len(gone) != 1 || gone[0].Name != "gone" || w.entries[2] != nil {
		t.Fatalf("prune: %+v", gone)
	}
}

func TestFeedTicketAndOwnerMarker(t *testing.T) {
	cases := map[string]Session{
		"TECH-291": {Task: "TECH-291-agents-cli-live-event-feed"},
		"OP-345":   {Name: "OP-345"},
		"":         {Name: "CLAUDE-SPARE", Title: "spare"},
	}
	for want, s := range cases {
		if got := feedTicket(s); got != want {
			t.Errorf("feedTicket(%+v) = %q, want %q", s, got, want)
		}
	}
	if !feedOwnerMarker([]string{"Done.", "OWNER: pick animation A or B", "", "> "}) {
		t.Error("marker in the final lines not seen")
	}
	lines := []string{"OWNER: old question"}
	for i := 0; i < 8; i++ {
		lines = append(lines, "later output")
	}
	if feedOwnerMarker(lines) {
		t.Error("scrolled-up marker still flagged")
	}
}

func TestFeedEventKeepsScreenTextOnlyWhenOptedIn(t *testing.T) {
	a := &watchApp{output: &watchOutput{}}
	s := watchSample{Session: Session{PID: 9, Task: "OP-345-fix", Tool: "claude", State: "idle"}}
	lines := []string{"one", "two", "three", "four"}
	t.Setenv("AGENTS_FEED_TEXT", "")
	a.queueEvent("stopped", s, lines)
	t.Setenv("AGENTS_FEED_TEXT", "1")
	a.queueEvent("stopped", s, lines)
	a.queueEvent("working", s, lines)
	var off, on, working feedEvent
	for i, v := range []*feedEvent{&off, &on, &working} {
		if err := json.Unmarshal(a.output.events[i], v); err != nil {
			t.Fatal(err)
		}
	}
	if off.Last != nil || working.Last != nil {
		t.Fatalf("screen text leaked: %+v %+v", off, working)
	}
	if strings.Join(on.Last, "|") != "two|three|four" || on.Ticket != "OP-345" || on.Tool != "claude" || on.Event != "stopped" {
		t.Fatalf("opted-in event: %+v", on)
	}
}

func TestFeedFilter(t *testing.T) {
	line := []byte(`{"time":"2026-12-10T15:00:00Z","event":"stopped","pid":42,"name":"OP-345","ticket":"OP-345","waiting_on":"idle / check"}`)
	legacy := []byte(`{"name":"CARDS-122","pid":1194348,"time":"2026-12-10T15:41:53Z","waiting_on":"idle / check"}`)
	check := func(args []string, l []byte, want bool) {
		t.Helper()
		p, _ := parseArgs(args)
		f, err := parseFeedFilter(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := f.decode(l); ok != want {
			t.Errorf("%v on %s: got %v", args, l, ok)
		}
	}
	check(nil, line, true)
	check([]string{"--session", "42"}, line, true)
	check([]string{"--session", "4"}, line, false)
	check([]string{"--session", "op-345"}, line, true)
	check([]string{"--event", "working,ended"}, line, false)
	check([]string{"--event", "stopped"}, legacy, true)
	check([]string{"--match", `"pid":42`}, line, true)
	check([]string{"--match", "CARDS"}, line, false)
	check(nil, []byte("not json"), false)
}

func TestFeedFollowSeesOnlyNewLinesAndSurvivesRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte("{\"old\":1}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got := make(chan string, 8)
	done := make(chan error, 1)
	go func() {
		done <- feedFollow(ctx, path, false, func(line []byte) bool {
			got <- string(line)
			return string(line) == "end"
		})
	}()
	time.Sleep(400 * time.Millisecond)
	appendLine := func(s string) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(s)
		f.Close()
	}
	appendLine("first\nsec")
	time.Sleep(400 * time.Millisecond)
	appendLine("ond\n")
	time.Sleep(400 * time.Millisecond)
	if err := os.Rename(path, feedPreviousPath(path)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("end\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	close(got)
	var lines []string
	for l := range got {
		lines = append(lines, l)
	}
	if strings.Join(lines, ",") != "first,second,end" {
		t.Fatalf("followed lines: %v", lines)
	}
}
