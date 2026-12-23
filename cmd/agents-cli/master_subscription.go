//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type subscriptionConfig struct {
	Home       string `json:"codex_home,omitempty"`
	Thread     string `json:"thread"`
	Binary     string `json:"binary"`
	Generation int64  `json:"generation"`
}

// A feed ID is local to a watcher. The map key (root PID) and these
// fields identify the same actionable stop when discovery rebuilds the feed.
type deliveredStop struct {
	RootStarted    string
	AgentPID       uint32
	Phase          string
	Signature      string
	Completion     string
	WatcherStarted string
}
type subscriptionState struct {
	DeliveredStops map[uint32]deliveredStop `json:"delivered_stops,omitempty"`
	Generation     int64                    `json:"generation"`
	Watcher        uint32                   `json:"watcher"`
	Started        string                   `json:"watcher_started"`
	Cursor         uint64                   `json:"cursor"`
	Delivered      int                      `json:"delivered"`
	Status         string                   `json:"status"`
}

func subscriptionWrite(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".subscription-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closing := f.Close()
	if err != nil {
		return err
	}
	if closing != nil {
		return closing
	}
	return os.Rename(f.Name(), path)
}
func subscriptionRead(path string, dst any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}

var subscriptionUUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func masterSubscriptionCommand(args []string) error {
	dir, err := watchDirectory(parsed{})
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "master-subscription.json")
	var cfg subscriptionConfig
	switch args[0] {
	case "subscribe":
		if len(args) != 3 || !filepath.IsAbs(args[1]) || !strings.EqualFold(filepath.Base(args[1]), "codex.exe") || !subscriptionUUID.MatchString(args[2]) {
			return errors.New("usage: master subscribe ABSOLUTE_CODEX_EXE THREAD_UUID")
		}
		if _, err = os.Stat(args[1]); err != nil {
			return err
		}
		cfg, err = updateMasterSubscription(path, args[1], args[2])
		if err != nil {
			return err
		}
	case "unsubscribe":
		if len(args) != 1 {
			return errors.New("usage: master unsubscribe")
		}
		if cfg, err = updateMasterSubscription(path, "", ""); err != nil {
			return err
		}
	case "subscription-status":
		if len(args) != 1 {
			return errors.New("usage: master subscription-status")
		}
		err = subscriptionRead(path, &cfg)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	var state subscriptionState
	if subscriptionRead(filepath.Join(dir, "master-subscription-state.json"), &state) != nil || state.Generation != cfg.Generation {
		state = subscriptionState{}
	}
	live := state.Watcher != 0 && startTime(state.Watcher).Format(time.RFC3339Nano) == state.Started
	emit(map[string]any{"enabled": cfg.Thread != "", "thread": cfg.Thread, "connected": live && cfg.Thread != "", "state": state})
	return nil
}

func updateMasterSubscription(path, bin, thread string) (subscriptionConfig, error) {
	var cfg subscriptionConfig
	err := withFileLock(path, func() error {
		if thread == "" {
			return subscriptionWrite(path, cfg)
		}
		err := subscriptionRead(path, &cfg)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if cfg.Thread != "" {
			if !strings.EqualFold(cfg.Thread, thread) || !strings.EqualFold(cfg.Binary, bin) {
				return errors.New("unsubscribe the current master before changing targets")
			}
			if cfg.Home != "" {
				return nil
			}
		} else {
			cfg = subscriptionConfig{Thread: thread, Binary: bin, Generation: time.Now().UnixNano()}
		}
		cfg.Home, err = masterHome(thread)
		if err != nil {
			return err
		}
		return subscriptionWrite(path, cfg)
	})
	return cfg, err
}

func subscriptionAllows(s watchSample, thread string) bool {
	if strings.EqualFold(s.ThreadID, thread) || strings.EqualFold(s.SessionID, thread) {
		return false
	}
	// A scanned Codex window can have no proven conversation identity.
	return s.Tool != "codex" || s.ThreadID != "" || s.SessionID != ""
}

type completedMirror struct{ root, marker string }

func (a *watchApp) runMasterSubscription(interval time.Duration, wake func(subscriptionConfig, masterEvent) (bool, error)) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	cfgPath := filepath.Join(a.dir, "master-subscription.json")
	statePath := filepath.Join(a.dir, "master-subscription-state.json")
	var state subscriptionState
	_ = subscriptionRead(statePath, &state)
	var attached int64
	var unsaved bool
	var retryID uint64
	var retryDelay time.Duration
	var retryAt time.Time
	for {
		select {
		case <-a.stop:
			return
		case <-tick.C:
		}
		var cfg subscriptionConfig
		if subscriptionRead(cfgPath, &cfg) != nil || cfg.Thread == "" {
			attached = 0
			continue
		}
		if unsaved && state.Generation == cfg.Generation {
			unsaved = subscriptionWrite(statePath, state) != nil
			if unsaved {
				continue
			}
		}
		f := a.master
		f.mu.Lock()
		if !f.ready {
			f.mu.Unlock()
			continue
		}
		if attached != cfg.Generation {
			retryID = 0
			clear(f.mirrors)
			cursor := f.next
			if state.Generation == cfg.Generation {
				cursor = 0
				if state.Watcher == uint32(os.Getpid()) && state.Started == a.started {
					cursor = state.Cursor
				}
			} else {
				state = subscriptionState{}
			}
			state.Generation, state.Watcher, state.Started = cfg.Generation, uint32(os.Getpid()), a.started
			state.Cursor, state.Status = cursor, "listening"
			for pid, stop := range f.current {
				if stop.event.ReadOnly && stop.event.ID <= cursor && stop.event.Session.MasterCompletion != "" {
					f.mirrors[pid] = completedMirror{stop.event.Session.RootStarted, stop.event.Session.MasterCompletion}
				}
			}
			f.mu.Unlock()
			if subscriptionWrite(statePath, state) == nil {
				attached = cfg.Generation
			}
			continue
		}
		if f.liveRoots != nil {
			before := len(state.DeliveredStops)
			for pid := range state.DeliveredStops {
				// A partial read may publish a new stop before its first inventory.
				if _, live := f.liveRoots[pid]; !live && f.current[pid] == nil {
					delete(state.DeliveredStops, pid)
				}
			}
			if len(state.DeliveredStops) != before {
				f.mu.Unlock()
				unsaved = subscriptionWrite(statePath, state) != nil
				continue
			}
		}
		var ev masterEvent
		for _, stop := range f.current {
			id := stop.event.ID
			if !stop.answered && id > state.Cursor && (ev.ID == 0 || id < ev.ID) {
				ev = stop.event
			}
		}
		lastMirror := f.mirrors[ev.Session.PID]
		f.mu.Unlock()
		if ev.ID == 0 || ev.ID == retryID && time.Now().Before(retryAt) {
			continue
		}
		// Persist before dispatch: a crash after queue acceptance cannot replay this stop.
		next := state
		next.Cursor = ev.ID
		next.Status = "listening"
		s := ev.Session
		lines, moreErr := f.more(s.PID, ev.ID)
		if s.Tool == "codex" && s.ThreadID == "" && s.SessionID == "" && s.AgentPID != 0 && s.NamingAgentStarted != "" && startTime(s.AgentPID).Format(time.RFC3339Nano) == s.NamingAgentStarted {
			s.ThreadID = resumeThread(commandLine(s.AgentPID))
			if s.ThreadID == "" {
				s.ThreadID = completedThread(s, lines, cfg.Thread, time.Now())
			}
		}
		allowed := subscriptionAllows(s, cfg.Thread)
		reason := "identity-unverified"
		if strings.EqualFold(s.ThreadID, cfg.Thread) || strings.EqualFold(s.SessionID, cfg.Thread) {
			reason = "self"
		}
		mirrorIdle := ev.ReadOnly && s.State == "idle" && s.PendingQuestions == 0 && strings.Contains(strings.ToLower(s.Name), "codex")
		marker := completedMirror{s.RootStarted, s.MasterCompletion}
		if mirrorIdle && (marker.marker == "" || lastMirror == marker) {
			allowed = false
			reason = "mirror-no-new-completion"
		}
		if moreErr != nil {
			allowed = false
			reason = "expired"
		}
		key := deliveredStop{RootStarted: s.RootStarted, AgentPID: s.AgentPID, Phase: s.Phase, Signature: s.Signature, Completion: s.MasterCompletion, WatcherStarted: a.started}
		previous, recorded := state.DeliveredStops[s.PID]
		if recorded && previous.WatcherStarted != a.started {
			previous.WatcherStarted = a.started
			if previous == key {
				allowed = false
				reason = "previously-dispatched"
			}
		}
		if allowed || reason == "previously-dispatched" {
			// Keep state untouched until the atomic file replacement succeeds.
			next.DeliveredStops = maps.Clone(state.DeliveredStops)
			if next.DeliveredStops == nil {
				next.DeliveredStops = map[uint32]deliveredStop{}
			}
			next.DeliveredStops[s.PID] = key
		}
		if allowed {
			next.Status = "dispatch pending confirmation"
		}
		if subscriptionWrite(statePath, next) != nil {
			continue
		}
		prior := state
		state = next
		if !allowed {
			subscriptionAudit(a.dir, ev, reason)
			continue
		}
		var current subscriptionConfig
		if subscriptionRead(cfgPath, &current) != nil || current != cfg {
			subscriptionAudit(a.dir, ev, "subscription-changed")
			continue
		}
		f.mu.Lock()
		currentStop := f.current[s.PID]
		expired := currentStop == nil || currentStop.answered || currentStop.event.ID != ev.ID
		if !expired && mirrorIdle {
			f.mirrors[s.PID] = marker
		}
		f.mu.Unlock()
		if expired {
			subscriptionAudit(a.dir, ev, "expired")
			continue
		}
		resume, err := wake(cfg, ev)
		var beforeStart wakeNotStarted
		if errors.As(err, &beforeStart) {
			if mirrorIdle {
				f.mu.Lock()
				if f.mirrors[s.PID] == marker {
					if lastMirror.marker == "" {
						delete(f.mirrors, s.PID)
					} else {
						f.mirrors[s.PID] = lastMirror
					}
				}
				f.mu.Unlock()
			}
			if retryID != ev.ID {
				retryDelay = interval
			} else {
				retryDelay = min(30*time.Second, 2*retryDelay)
			}
			retryID, retryAt = ev.ID, time.Now().Add(retryDelay)
			state = prior
			state.Status = fmt.Sprintf("wake not started; retrying: %v", err)
			unsaved = subscriptionWrite(statePath, state) != nil
			subscriptionAudit(a.dir, ev, "retry-before-start")
			continue
		}
		retryID = 0
		if err != nil {
			subscriptionAudit(a.dir, ev, "delivery-unconfirmed")
			state.Status = fmt.Sprintf("delivery unconfirmed: %v", err)
		} else {
			subscriptionAudit(a.dir, ev, "queued")
			state.Delivered++
			state.Status = "listening"
			if !resume {
				state.Status = "queued; this Codex has no resume option"
			}
		}
		unsaved = subscriptionWrite(statePath, state) != nil
	}
}
