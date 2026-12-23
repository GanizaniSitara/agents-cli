//go:build windows

package main

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"
)

// A feed lives for one watcher lifetime. Its cursor is scoped to that instance.
type masterEvent struct {
	ID       uint64
	Session  watchSample
	Lines    []string
	ReadOnly bool
}

type masterStop struct {
	event    masterEvent
	context  []string
	answered bool
}

type masterFeed struct {
	vibePending map[uint32]vibePendingStop
	mu          sync.Mutex
	next        uint64
	current     map[uint32]*masterStop
	changed     chan struct{}
	ready       bool
	mirrors     map[uint32]completedMirror
	liveRoots   map[uint32]string // immutable inventory from the last complete scan
}

type vibePendingStop struct {
	sample watchSample
	since  time.Time
}

var selectedMasterChoice = regexp.MustCompile(`^[›❯]\s*[0-9]+[.)]\s+\S`)

func newMasterFeed() *masterFeed {
	return &masterFeed{mirrors: map[uint32]completedMirror{}, current: make(map[uint32]*masterStop), changed: make(chan struct{}), vibePending: map[uint32]vibePendingStop{}}
}

func masterLines(lines []string) []string {
	var result []string
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.Trim(line, "─━") == "" ||
			(strings.HasPrefix(line, "›") || strings.HasPrefix(line, "❯")) && !selectedMasterChoice.MatchString(line) ||
			strings.Contains(line, "Context ") && strings.Contains(line, "% left") ||
			strings.Contains(line, "for shortcuts") || strings.Contains(line, "f2 to view") ||
			strings.HasPrefix(line, "Worked for ") {
			continue
		}
		r := []rune(line)
		if len(r) > 400 {
			line = string(r[:400])
		}
		result = append(result, line)
	}
	if len(result) > 24 {
		result = result[len(result)-24:]
	}
	return result
}

// observe consumes the tracker's decision and lines from the same cached read.
// Call forget on removal. No console access takes place in this adapter.
func (f *masterFeed) observe(e watchEntry, lines []string) {
	f.observeAt(e, lines, time.Now())
}
func (f *masterFeed) observeAt(e watchEntry, lines []string, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := e.Sample
	old := f.current[s.PID]
	if !e.Stopped || e.Parked || e.Dismissed || s.PollingMuted || !e.Attention {
		delete(f.current, s.PID)
		delete(f.vibePending, s.PID)
		return
	}
	if s.State == "unknown" {
		return
	}
	if s.Tool == "vibe" {
		p, ok := f.vibePending[s.PID]
		if !ok || !watchSameClickSession(p.sample, s) || p.sample.Phase != s.Phase || p.sample.State != s.State || p.sample.MasterPrompt != s.MasterPrompt {
			delete(f.current, s.PID)
			f.vibePending[s.PID] = vibePendingStop{sample: s, since: now}
			if f.ready {
				return
			}
		}
		if f.ready && now.Sub(p.since) < 3*time.Second {
			return
		}
	}
	ctx := masterLines(lines)
	if old != nil && watchSameClickSession(old.event.Session, s) && old.event.Session.RootStarted == s.RootStarted &&
		sameMasterPhase(old.event.Session, s) && old.event.Session.PendingQuestions == s.PendingQuestions && old.event.ReadOnly == s.ReadOnly && old.event.Session.MasterCompletion == s.MasterCompletion {
		old.context = ctx
		return
	}
	f.next++
	excerpt := ctx
	if len(excerpt) > 4 {
		excerpt = excerpt[len(excerpt)-4:]
	}
	f.current[s.PID] = &masterStop{event: masterEvent{f.next, s, excerpt, s.ReadOnly}, context: ctx}
	close(f.changed)
	f.changed = make(chan struct{})
}

func sameMasterPhase(stop, current watchSample) bool {
	return stop.Phase == current.Phase || stop.Phase == "finished" && current.Phase == "idle"
}

func (f *masterFeed) forget(pid uint32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.current, pid)
	delete(f.vibePending, pid)
}

func (f *masterFeed) wait(ctx context.Context, after uint64) (masterEvent, error) {
	for {
		f.mu.Lock()
		var next *masterStop
		for _, s := range f.current {
			if !s.answered && s.event.ID > after && (next == nil || s.event.ID < next.event.ID) {
				next = s
			}
		}
		ch := f.changed
		if next != nil {
			event := next.event
			event.Lines = append([]string(nil), event.Lines...)
			f.mu.Unlock()
			return event, nil
		}
		f.mu.Unlock()
		select {
		case <-ctx.Done():
			return masterEvent{}, ctx.Err()
		case <-ch:
		}
	}
}

func (f *masterFeed) more(pid uint32, id uint64) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.current[pid]
	if s == nil || s.event.ID != id || s.answered {
		return nil, errors.New("stop expired")
	}
	return append([]string(nil), s.context...), nil
}

// Serialize preflight and transport start with stop replacement. Once started,
// delivery is uncertain and a second dispatch must be refused.
func (f *masterFeed) claim(pid uint32, id uint64, start func(watchSample) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.current[pid]
	if s == nil || s.event.ID != id || s.answered {
		return errors.New("stop expired")
	}
	if s.event.ReadOnly {
		return errors.New("read-only mirror")
	}
	if err := start(s.event.Session); err != nil {
		return err
	}
	s.answered = true
	return nil
}
