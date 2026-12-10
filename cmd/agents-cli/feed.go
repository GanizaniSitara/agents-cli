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
	"strconv"
	"strings"
	"time"
)

// The feed is the watcher's events.jsonl: one line per session transition
// (stopped, working, ended). Agents read it with `feed`, stream it with
// `feed --follow` and block on it with `feed wait`, so they can react to other
// sessions without polling screens or running a model.
type feedEvent struct {
	Time      string   `json:"time"`
	Event     string   `json:"event,omitempty"`
	PID       uint32   `json:"pid"`
	Name      string   `json:"name"`
	Ticket    string   `json:"ticket,omitempty"`
	Tool      string   `json:"tool,omitempty"`
	State     string   `json:"state,omitempty"`
	Phase     string   `json:"phase,omitempty"`
	WaitingOn string   `json:"waiting_on,omitempty"`
	Owner     bool     `json:"owner,omitempty"`
	Last      []string `json:"last,omitempty"`
}

const (
	feedLogLimit   = 4 << 20 // rotate to events.previous.jsonl beyond this
	feedLastLines  = 3
	feedTextMarker = "feed-text" // presence opts screen excerpts into the feed
	feedOwnerTag   = "OWNER:"
)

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
	events  map[string]bool
	match   *regexp.Regexp
}

func parseFeedFilter(p parsed) (feedFilter, error) {
	f := feedFilter{session: strings.ToLower(p.str("session", ""))}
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
	if f.session != "" {
		if pid, err := strconv.ParseUint(f.session, 10, 32); err == nil {
			if uint32(pid) != e.PID {
				return e, false
			}
		} else if !strings.Contains(strings.ToLower(e.Name), f.session) && !strings.Contains(strings.ToLower(e.Ticket), f.session) {
			return e, false
		}
	}
	if f.events != nil && !f.events[e.Event] {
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
	p, err := parseArgs(args, "follow")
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
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		var found *feedEvent
		err = feedFollow(ctx, path, func(line []byte) bool {
			if e, ok := filter.decode(line); ok {
				found = &e
				return true
			}
			return false
		})
		if found != nil {
			emit(map[string]interface{}{"reason": "matched", "event": found})
			return nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			emit(map[string]interface{}{"reason": "timeout", "log": path})
			return nil
		}
		return err
	}
	if len(p.pos) > 0 {
		return fmt.Errorf("unknown feed subcommand %q", p.pos[0])
	}
	if p.boolean("follow") {
		out := bufio.NewWriter(os.Stdout)
		return feedFollow(context.Background(), path, func(line []byte) bool {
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
	events := []feedEvent{}
	for _, name := range []string{feedPreviousPath(path), path} {
		b, err := os.ReadFile(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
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
	emit(map[string]interface{}{"count": len(events), "events": events, "log": path})
	return nil
}

// feedFollow calls fn for every complete line appended after it starts, until
// fn returns true or ctx ends. A shrinking file means the watcher rotated it.
func feedFollow(ctx context.Context, path string, fn func([]byte) bool) error {
	offset := int64(-1)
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
			if f, err := os.Open(path); err == nil {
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
