//go:build windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// The feed is the watcher's events.jsonl: one line per session transition
// (stopped, working, ended). Agents read it with `feed`, stream it with
// `feed --follow` and block on it with `feed wait`, so they can react to other
// sessions without polling screens or running a model.
type feedEvent struct {
	Reopen    *recentSession `json:"reopen,omitempty"`
	Time      string         `json:"time"`
	Event     string         `json:"event,omitempty"`
	PID       uint32         `json:"pid"`
	Name      string         `json:"name"`
	Ticket    string         `json:"ticket,omitempty"`
	Tool      string         `json:"tool,omitempty"`
	State     string         `json:"state,omitempty"`
	Phase     string         `json:"phase,omitempty"`
	WaitingOn string         `json:"waiting_on,omitempty"`
	Owner     bool           `json:"owner,omitempty"`
	Ask       bool           `json:"ask,omitempty"`
	Last      []string       `json:"last,omitempty"`
}

// needsOwner separates a stop that waits on the owner (a question, the
// OWNER: marker, an input prompt or an error such as a usage limit) from a
// plain progress report.
func (e feedEvent) needsOwner() bool {
	return e.Event == "stopped" && (e.Ask || e.Owner || e.State == "prompt" || e.State == "error")
}

// feedAsk reports whether the agent's final lines put a question, so a
// waiter can skip progress reports. A plain text test; no model reads them.
func feedAsk(lines []string) bool {
	for _, line := range feedLast(masterLines(lines)) {
		if strings.HasSuffix(line, "?") || strings.Contains(line, "? ") {
			return true
		}
	}
	return false
}

const (
	feedLogLimit   = 4 << 20 // rotate to events.previous.jsonl beyond this
	feedLastLines  = 3
	feedTextMarker = "feed-text" // presence opts screen excerpts into the feed
	feedOwnerTag   = "OWNER:"
	// Milliseconds keep `wait --after CURSOR` from dropping a second event
	// logged in the same second; RFC3339 parsing accepts either form.
	feedTimeLayout = "2006-01-02T15:04:05.000Z07:00"
)

// feedLast keeps the final lines of the agent's output. Claude's composer and
// status footer survive masterLines, so trailing footer lines go first;
// otherwise every Claude stop would quote its own status bar.
func feedLast(lines []string) []string {
	end := len(lines)
	for end > 0 && feedFooter(lines[end-1]) {
		end--
	}
	return lines[max(0, end-feedLastLines):end]
}

func feedFooter(line string) bool {
	r := []rune(line)
	return len(r) > 0 && (r[0] == '─' || r[0] == '━') || // labelled composer rule
		claudeCompactNotice.MatchString(line) ||
		line == ">" || strings.HasPrefix(line, "> ") || // composer, possibly with a draft
		strings.HasPrefix(line, "⏵") || strings.HasPrefix(line, "⏸") || strings.Contains(line, "shift+tab") ||
		strings.HasPrefix(line, "✻ ") && strings.Contains(line, " for ") || // "✻ Worked for 11m 34s · done 18:29"
		watchContext([]string{line}) != "" // status line with the context gauge
}

var feedTicketPattern = regexp.MustCompile(`^[A-Z][A-Z0-9]+-[0-9]+`)

func feedTicket(s Session) string {
	for _, v := range []string{s.Task, s.Name, s.Title} {
		if id := feedTicketPattern.FindString(v); id != "" {
			return id
		}
	}
	return ""
}

// An agent that needs the owner ends its message with a line containing
// OWNER:. Only the last few visible lines count, so an old request that has
// scrolled up does not keep flagging the session.
func feedOwnerMarker(lines []string) bool {
	text := masterLines(lines)
	for i := len(text) - 1; i >= 0 && i >= len(text)-6; i-- {
		if strings.Contains(text[i], feedOwnerTag) {
			return true
		}
	}
	return false
}

func feedPreviousPath(path string) string {
	return strings.TrimSuffix(path, ".jsonl") + ".previous.jsonl"
}

type feedFilter struct {
	session string
	except  []string
	events  map[string]bool
	match   *regexp.Regexp
	ask     bool // only stops that need the owner
}

// feedSessionIs matches a numeric ref against the pid and anything else
// against the name or ticket, ignoring case. ref is already lower case.
func feedSessionIs(ref string, e feedEvent) bool {
	if pid, err := strconv.ParseUint(ref, 10, 32); err == nil {
		return uint32(pid) == e.PID
	}
	return strings.Contains(strings.ToLower(e.Name), ref) || strings.Contains(strings.ToLower(e.Ticket), ref)
}

func parseFeedFilter(p parsed) (feedFilter, error) {
	f := feedFilter{session: strings.ToLower(p.str("session", "")), ask: p.boolean("ask")}
	if v := p.str("except", ""); v != "" {
		for _, ref := range strings.Split(strings.ToLower(v), ",") {
			if ref = strings.TrimSpace(ref); ref == "self" {
				// A coordinator waiting on the feed must not wake on its own stop.
				processes, err := snapshot()
				if err != nil {
					return f, err
				}
				root := processes.selfRoot()
				if root == 0 {
					return f, errors.New("--except self: cannot identify this session; pass its pid")
				}
				ref = strconv.FormatUint(uint64(root), 10)
			}
			if ref != "" {
				f.except = append(f.except, ref)
			}
		}
	}
	if v := p.str("event", ""); v != "" {
		f.events = map[string]bool{}
		for _, e := range strings.Split(v, ",") {
			f.events[strings.TrimSpace(e)] = true
		}
	}
	if m := p.str("match", ""); m != "" {
		re, err := regexp.Compile(m)
		if err != nil {
			return f, fmt.Errorf("--match: %v", err)
		}
		f.match = re
	}
	return f, nil
}

// decode parses one line and reports whether it passes the filter. Records
// written before the event field existed were all stop notifications.
func (f feedFilter) decode(line []byte) (feedEvent, bool) {
	var e feedEvent
	if json.Unmarshal(line, &e) != nil {
		return e, false
	}
	if e.Event == "" {
		e.Event = "stopped"
	}
	if f.session != "" && !feedSessionIs(f.session, e) {
		return e, false
	}
	for _, ref := range f.except {
		if feedSessionIs(ref, e) {
			return e, false
		}
	}
	if f.events != nil && !f.events[e.Event] {
		return e, false
	}
	if f.ask && !e.needsOwner() {
		return e, false
	}
	if f.match != nil && !f.match.Match(line) {
		return e, false
	}
	return e, true
}

func cmdFeed(args []string) error {
	for _, a := range args {
		if a == "--help" || a == "-h" {
			printHelp()
			return nil
		}
	}
	p, err := parseArgs(args, "follow", "ask")
	if err != nil {
		return err
	}
	dir, err := watchDirectory(p)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "events.jsonl")
	if len(p.pos) > 0 && p.pos[0] == "text" {
		return feedText(dir, p.pos[1:])
	}
	filter, err := parseFeedFilter(p)
	if err != nil {
		return err
	}
	if len(p.pos) > 0 && p.pos[0] == "wait" {
		timeout, err := p.durationFlag("timeout", 10*time.Minute)
		if err != nil || timeout <= 0 {
			return errors.New("--timeout must be a positive duration")
		}
		batch, err := p.durationFlag("batch", 0)
		if err != nil || batch < 0 {
			return errors.New("--batch must be a nonnegative duration")
		}
		var after time.Time
		if v := p.str("after", ""); v != "" {
			if after, err = time.Parse(time.RFC3339, v); err != nil {
				return fmt.Errorf("--after: %v", err)
			}
		}
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		events, matched, err := feedWait(ctx, path, filter, after, batch)
		if len(events) > 0 {
			out := map[string]interface{}{"reason": "matched", "matched": matched, "events": events, "cursor": events[len(events)-1].Time}
			if filter.ask {
				// One wake carries the whole list: new asks in events, older
				// ones still unanswered in waiting.
				fresh := map[uint32]bool{}
				for _, e := range events {
					fresh[e.PID] = true
				}
				waiting := []feedEvent{}
				for _, e := range feedOpen(dir, path, filter) {
					if !fresh[e.PID] {
						waiting = append(waiting, e)
					}
				}
				out["waiting"] = waiting
			}
			emit(out)
			return nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			if after.IsZero() {
				after = start
			}
			emit(map[string]interface{}{"reason": "timeout", "cursor": after.Format(feedTimeLayout), "log": path})
			return nil
		}
		return err
	}
	if len(p.pos) > 0 && p.pos[0] == "asks" {
		open := feedOpen(dir, path, filter)
		emit(map[string]interface{}{"count": len(open), "waiting": open, "log": path})
		return nil
	}
	if len(p.pos) > 0 {
		return fmt.Errorf("unknown feed subcommand %q", p.pos[0])
	}
	if p.boolean("follow") {
		out := bufio.NewWriter(os.Stdout)
		return feedFollow(context.Background(), path, false, func(line []byte) bool {
			if _, ok := filter.decode(line); ok {
				out.Write(line)
				out.WriteByte('\n')
				out.Flush()
			}
			return false
		})
	}
	since, err := p.durationFlag("since", 0)
	if err != nil || since < 0 {
		return errors.New("--since must be a nonnegative duration")
	}
	limit, err := p.intFlag("limit", 50)
	if err != nil || limit < 1 || limit > 1000 {
		return errors.New("--limit must be between 1 and 1000")
	}
	events, err := feedHistory(path, filter, since, limit)
	if err != nil {
		return err
	}
	emit(map[string]interface{}{"count": len(events), "events": events, "log": path})
	return nil
}

func feedHistory(path string, filter feedFilter, since time.Duration, limit int) ([]feedEvent, error) {
	events := []feedEvent{}
	for _, name := range []string{feedPreviousPath(path), path} {
		b, err := os.ReadFile(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, line := range bytes.Split(b, []byte("\n")) {
			e, ok := filter.decode(line)
			if !ok {
				continue
			}
			if since > 0 {
				if at, err := time.Parse(time.RFC3339, e.Time); err != nil || at.Before(time.Now().Add(-since)) {
					continue
				}
			}
			events = append(events, e)
		}
	}
	if len(events) > limit {
		events = events[len(events)-limit:]
	}
	return events, nil
}

// feedOpen lists what waits on the owner now: each session's newest event,
// kept when it needs the owner and the watcher still lists the session. A
// session that started working again or ended drops off by itself.
func feedOpen(dir, path string, filter feedFilter) []feedEvent {
	filter.ask, filter.events, filter.match = false, nil, nil
	latest := map[uint32]feedEvent{}
	for _, name := range []string{feedPreviousPath(path), path} {
		b, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		for _, line := range bytes.Split(b, []byte("\n")) {
			if e, ok := filter.decode(line); ok {
				latest[e.PID] = e
			}
		}
	}
	live := map[uint32]bool{}
	var receipt watchReceipt
	if b, err := os.ReadFile(filepath.Join(dir, "status.json")); err == nil && json.Unmarshal(b, &receipt) == nil {
		for _, row := range receipt.Sessions {
			live[row.Sample.PID] = true
		}
	}
	open := []feedEvent{}
	for pid, e := range latest {
		if e.needsOwner() && (len(live) == 0 || live[pid]) {
			open = append(open, e)
		}
	}
	sort.Slice(open, func(i, j int) bool { return open[i].Time < open[j].Time })
	return open
}

// feedWait collects matching events until the batch window after the first
// match closes, keeping only the newest per session, so a burst of stops
// costs a waiting agent one wake. With after set it first replays logged
// events newer than that time, so re-arming with the returned cursor misses
// nothing written in between.
func feedWait(ctx context.Context, path string, filter feedFilter, after time.Time, batch time.Duration) (events []feedEvent, matched int, err error) {
	window, closeWindow := context.WithCancel(ctx)
	defer closeWindow()
	take := func(line []byte) bool {
		e, ok := filter.decode(line)
		if !ok {
			return false
		}
		if !after.IsZero() {
			if at, err := time.Parse(time.RFC3339, e.Time); err != nil || !at.After(after) {
				return false
			}
		}
		matched++
		for i := range events {
			if events[i].PID == e.PID {
				events = append(events[:i], events[i+1:]...)
				break
			}
		}
		events = append(events, e)
		if matched == 1 {
			if batch <= 0 {
				return true
			}
			time.AfterFunc(batch, closeWindow)
		}
		return false
	}
	if !after.IsZero() {
		if b, err := os.ReadFile(feedPreviousPath(path)); err == nil {
			for _, line := range bytes.Split(b, []byte("\n")) {
				if take(line) {
					return events, matched, nil
				}
			}
		}
	}
	err = feedFollow(window, path, !after.IsZero(), take)
	if len(events) > 0 {
		err = nil
	}
	return events, matched, err
}

// openFeedReadShared opens the feed for reading with delete sharing, so the
// writer's rotation rename cannot fail with ERROR_SHARING_VIOLATION while a
// follower happens to hold the file open mid-poll. os.Open does not request
// FILE_SHARE_DELETE, which made rotation intermittently fail under load.
func openFeedReadShared(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// feedFollow calls fn for every complete line appended after it starts (or
// every line, fromStart), until fn returns true or ctx ends. A shrinking file
// means the watcher rotated it.
func feedFollow(ctx context.Context, path string, fromStart bool, fn func([]byte) bool) error {
	offset := int64(-1)
	if fromStart {
		offset = 0
	}
	var partial []byte
	for {
		info, err := os.Stat(path)
		switch {
		case err != nil:
			if offset < 0 {
				offset = 0 // not created yet: everything it receives is new
			}
		case offset < 0:
			offset = info.Size()
		case info.Size() < offset:
			offset, partial = 0, nil
		}
		if err == nil && info.Size() > offset {
			if f, err := openFeedReadShared(path); err == nil {
				if _, err = f.Seek(offset, io.SeekStart); err == nil {
					b, _ := io.ReadAll(f)
					offset += int64(len(b))
					partial = append(partial, b...)
				}
				f.Close()
			}
			for {
				i := bytes.IndexByte(partial, '\n')
				if i < 0 {
					break
				}
				line := partial[:i]
				partial = partial[i+1:]
				if fn(line) {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func feedText(dir string, args []string) error {
	marker := filepath.Join(dir, feedTextMarker)
	if len(args) == 1 && args[0] == "on" {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			return err
		}
	} else if len(args) == 1 && args[0] == "off" {
		if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else if len(args) != 0 {
		return errors.New("usage: agents-cli feed text [on|off]")
	}
	_, err := os.Stat(marker)
	emit(map[string]interface{}{"feed_text": err == nil, "applies": "from the next watcher start"})
	return nil
}
