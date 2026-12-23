//go:build windows

package main

import "time"

// Send failures independently of scan completion: the worker may die on its next read.
func watchPublishFailure(batch watchBatch, failure watchReaderError, encode func(any) error) error {
	return encode(watchBatch{Partial: true, Stage: batch.Stage, ReadingPID: batch.ReadingPID, ReadingRoot: batch.ReadingRoot, Failures: []watchReaderError{failure}})
}

// Managed work PCs (endpoint protection hooking OpenProcess/ReadProcessMemory,
// a dozen uncached Copilot consoles) can exceed 4s on one step.
const watchReadDeadline = 10 * time.Second

// Allow a bounded read, the normal two-second pause and scheduling slack.
const watchHeartbeatTimeout = 15 * time.Second

type watchReadCooldown struct {
	Root        string
	Until       time.Time
	DeniedDelay time.Duration `json:",omitempty"`
}
type watchCooldowns map[uint32]watchReadCooldown

func (c watchCooldowns) active(pid uint32, root string, now time.Time) bool {
	entry := c[pid]
	if entry.Root != root {
		delete(c, pid)
		return false
	}
	return now.Before(entry.Until)
}

func (c watchCooldowns) deferRead(pid uint32, root string, denied bool, now time.Time) watchReadCooldown {
	delay := 30 * time.Second
	entry := watchReadCooldown{Root: root}
	if denied {
		if previous := c[pid]; previous.Root == root {
			delay = max(delay, min(5*time.Minute, previous.DeniedDelay*2))
		}
		entry.DeniedDelay = delay
	}
	entry.Until = now.Add(delay)
	c[pid] = entry
	return entry
}

func watchScreenCacheLifetime(hwnd, foreground uintptr) time.Duration {
	if hwnd != 0 && hwnd == foreground {
		return 0 // submissions must not depend on console-change events
	}
	// At the normal two-second cadence this permits only one cached scan.
	// A missed console event must not leave a waiting row stale for ten seconds.
	return 3 * time.Second
}

func watchScreenDirty(sample watchSample, dirty map[uintptr]bool) bool {
	return dirty[sample.HWND] || dirty[sample.ConsoleHWND]
}

func watchPreferRead(sessions []Session, pid uint32) []Session {
	for i, s := range sessions {
		if pid != 0 && s.PID == pid && i > 0 {
			ordered := make([]Session, 0, len(sessions))
			ordered = append(ordered, s)
			ordered = append(ordered, sessions[:i]...)
			return append(ordered, sessions[i+1:]...)
		}
	}
	return sessions
}

// A progressing scan can take longer than one read's hard deadline. Publish
// each completed row before the next read; partial batches cannot remove rows.
func watchPublishProgress(batch watchBatch, published *int, encode func(any) error, reset func(time.Duration) bool) error {
	progress := watchBatch{Partial: true, Stage: batch.Stage, ReadingPID: batch.ReadingPID, ReadingRoot: batch.ReadingRoot, Samples: batch.Samples[*published:], Error: batch.Error, ConsoleEvents: batch.ConsoleEvents}
	progress.Desktops, progress.CurrentDesktop = batch.Desktops, batch.CurrentDesktop
	if err := encode(progress); err != nil {
		return err
	}
	*published = len(batch.Samples)
	reset(watchReadDeadline)
	return nil
}

// A restarted reader begins after the console it last attempted, so one hung
// console cannot repeatedly prevent every later session from being sampled.
func watchReadOrder(sessions []Session, afterPID uint32) []Session {
	for i, s := range sessions {
		if s.PID == afterPID && i+1 < len(sessions) {
			ordered := append([]Session(nil), sessions[i+1:]...)
			return append(ordered, sessions[:i+1]...)
		}
	}
	return sessions
}

func watchUnavailableSample(s watchSample, reason string) watchSample {
	s.DraftPresent = false
	s.State, s.Phase, s.Reason = "unknown", "unknown", reason
	s.Working, s.PendingQuestions, s.WorkProcesses = false, 0, 0
	s.Agents = watchAgents{Source: "status unavailable"}
	return s
}

func (w *watchTracker) unavailable(reason string, now time.Time) {
	for _, entry := range w.entries {
		entry.unavailable(reason, now)
	}
}

func (entry *watchEntry) unavailable(reason string, now time.Time) {
	if entry.Sample.State != "unknown" {
		entry.Changed = now
	}
	entry.Sample = watchUnavailableSample(entry.Sample, reason)
	entry.Candidate = time.Time{}
}

func watchConsoleTimeout(e *watchReaderError) uint32 {
	if e == nil || e.Code != "WR104" {
		return 0
	}
	switch e.Stage {
	case "read.attach", "read.title", "read.open", "read.bounds", "read.screen":
		return e.PID
	}
	return 0
}

// Both desktop fields are empty when the replacement worker skips its
// desktop query. A completed lookup supplies a label even for an unknown ID.
func restoreWatchDesktop(s *watchSample, previous *watchEntry) {
	if previous == nil || s.Desktop != "" || s.DesktopID != "" {
		return
	}
	old := previous.Sample
	if s.RootStarted != "" && s.RootStarted == old.RootStarted && s.HWND == old.HWND && s.WindowStarted == old.WindowStarted {
		s.Desktop, s.DesktopID = old.Desktop, old.DesktopID
	}
}

func watchDesktopRetry(e *watchReaderError) time.Time {
	if e != nil && e.Code == "WR104" && (e.Stage == "desktop" || e.Stage == "read.desktop") {
		return e.Time.Add(30 * time.Second)
	}
	return time.Time{}
}

func pruneMissingPIDs[V any](entries map[uint32]V, alive map[uint32]string) {
	for pid := range entries {
		if _, ok := alive[pid]; !ok {
			delete(entries, pid)
		}
	}
}
