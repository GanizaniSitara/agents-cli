//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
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

func TestFeedLastSkipsClaudeFooter(t *testing.T) {
	for _, footer := range [][]string{
		{"──────────── OP-345 ─", "admin | Opus 5.5 | ctx 73% left", "⏵⏵ bypass permissions on (shift+tab to cycle) · ← 13 agents"},
		{">", "agents-cli | Opus 5.5 | ctx 100% left", "⏵⏵ auto mode on (shift+tab to cycle) · ← 13 agents"},
		{"> half-typed draft", "⏸ plan mode on (shift+tab to cycle)"},
	} {
		lines := append([]string{"earlier", "Tests pass.", "Shall I install it?"}, footer...)
		if got := strings.Join(feedLast(lines), "|"); got != "earlier|Tests pass.|Shall I install it?" {
			t.Errorf("footer %q: got %q", footer, got)
		}
	}
	codex := []string{"plus £6.65 postage.", "numbers.", "• 👍"}
	if got := strings.Join(feedLast(codex), "|"); got != strings.Join(codex, "|") {
		t.Errorf("codex text changed: %q", got)
	}
	if got := feedLast([]string{">", "admin | Opus 5.5 | ctx 50% left"}); len(got) != 0 {
		t.Errorf("footer only: %q", got)
	}
}

func TestFeedAskSeparatesQuestionsFromProgress(t *testing.T) {
	footer := []string{"", "✻ Worked for 11m 34s · done 18:29", "────────", "> ", "admin | Opus 5.5 | ctx 73% left"}
	ask := append([]string{"the repo's whole history.", "OK to trigger the UAC prompt for the restart now?"}, footer...)
	mid := append([]string{"Shall I fix that? Details are on TECH-291."}, footer...)
	progress := append([]string{"● Gemini is running cleanly: 899 of 4,678 batches done.", "I've restarted the watcher for another 30 minutes."}, footer...)
	if !feedAsk(ask) || !feedAsk(mid) || feedAsk(progress) {
		t.Fatalf("ask %v mid %v progress %v", feedAsk(ask), feedAsk(mid), feedAsk(progress))
	}
	if got := strings.Join(feedLast(masterLines(ask)), "|"); strings.Contains(got, "Worked for") {
		t.Fatalf("turn timer kept: %q", got)
	}
}

func TestFeedOpenListsLiveSessionsWaitingOnOwner(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	log := strings.Join([]string{
		`{"time":"2026-12-10T18:01:00.000Z","event":"stopped","pid":1,"name":"asked","ask":true}`,
		`{"time":"2026-12-10T18:02:00.000Z","event":"stopped","pid":2,"name":"answered","ask":true}`,
		`{"time":"2026-12-10T18:03:00.000Z","event":"working","pid":2,"name":"answered"}`,
		`{"time":"2026-12-10T18:04:00.000Z","event":"stopped","pid":3,"name":"progress","state":"idle"}`,
		`{"time":"2026-12-10T18:05:00.000Z","event":"stopped","pid":4,"name":"gone","state":"prompt"}`,
		`{"time":"2026-12-10T18:00:30.000Z","event":"stopped","pid":5,"name":"limit","state":"error"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	status := `{"sessions":[{"window":{"pid":1}},{"window":{"pid":2}},{"window":{"pid":3}},{"window":{"pid":5}}]}`
	if err := os.WriteFile(filepath.Join(dir, "status.json"), []byte(status), 0600); err != nil {
		t.Fatal(err)
	}
	p, _ := parseArgs([]string{"--ask", "--event", "stopped"}, "follow", "ask")
	f, _ := parseFeedFilter(p)
	var names []string
	for _, e := range feedOpen(dir, path, f) {
		names = append(names, e.Name)
	}
	if strings.Join(names, ",") != "limit,asked" {
		t.Fatalf("open: %v", names)
	}
	if _, ok := f.decode([]byte(`{"event":"stopped","pid":3,"state":"idle"}`)); ok {
		t.Fatal("--ask let a progress report through")
	}
}

func TestFeedExceptHidesNamedSessions(t *testing.T) {
	p, _ := parseArgs([]string{"--except", "42,claude-spare"})
	f, err := parseFeedFilter(p)
	if err != nil {
		t.Fatal(err)
	}
	for line, want := range map[string]bool{
		`{"event":"stopped","pid":42,"name":"OP-345"}`:                   false,
		`{"event":"stopped","pid":7,"name":"CLAUDE-SPARE"}`:              false,
		`{"event":"stopped","pid":8,"name":"EBAY"}`:                      true,
		`{"event":"stopped","pid":420,"name":"other","ticket":"TECH-1"}`: true,
	} {
		if _, ok := f.decode([]byte(line)); ok != want {
			t.Errorf("%s: got %v", line, ok)
		}
	}
}

func TestFeedWaitBatchesAndResumesFromCursor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	at := func(sec int) string { return time.Date(2026, 12, 10, 17, 0, sec, 0, time.UTC).Format(feedTimeLayout) }
	line := func(sec int, pid int, event string) string {
		return `{"time":"` + at(sec) + `","event":"` + event + `","pid":` + strconv.Itoa(pid) + `,"name":"S` + strconv.Itoa(pid) + `"}` + "\n"
	}
	// Already logged before the wait: two stops after the cursor and one at it.
	old := line(1, 1, "stopped") + line(2, 2, "stopped") + line(3, 1, "working") + line(4, 1, "stopped")
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	p, _ := parseArgs([]string{"--event", "stopped"})
	f, _ := parseFeedFilter(p)
	cursor, _ := time.Parse(time.RFC3339, at(1))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	events, matched, err := feedWait(ctx, path, f, cursor, 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	// pid 1 at the cursor is skipped; its later stop replaces nothing older.
	if matched != 2 || len(events) != 2 || events[0].PID != 2 || events[1].PID != 1 || events[1].Time != at(4) {
		t.Fatalf("replay: matched %d %+v", matched, events)
	}
	// Without a batch window the first new match returns at once.
	go func() {
		time.Sleep(400 * time.Millisecond)
		fh, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		fh.WriteString(line(5, 3, "working") + line(6, 3, "stopped") + line(7, 4, "stopped"))
		fh.Close()
	}()
	events, matched, err = feedWait(ctx, path, f, time.Time{}, 0)
	if err != nil || matched != 1 || len(events) != 1 || events[0].PID != 3 {
		t.Fatalf("live: %v matched %d %+v", err, matched, events)
	}
	short, stop := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer stop()
	if events, _, err = feedWait(short, path, f, time.Time{}, time.Second); len(events) != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("quiet wait: %v %+v", err, events)
	}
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
