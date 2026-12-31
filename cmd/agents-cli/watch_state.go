//go:build windows

package main

import (
	"sort"
	"time"
)

type watchSample struct {
	Reopen           *recentSession `json:"reopen,omitempty"`
	ConsoleHWND      uintptr        `json:"console_hwnd,omitempty"`
	TerminalTabIndex int            `json:"terminal_tab_index,omitempty"`
	TerminalTabCount int            `json:"terminal_tab_count,omitempty"`
	TerminalTabName  string         `json:"terminal_tab_name,omitempty"`
	MasterPrompt     string         `json:"master_prompt,omitempty"`
	MasterLines      []string       `json:"master_lines,omitempty"`
	MasterCompletion string         `json:"master_completion,omitempty"`
	Session
	SuggestedName      string      `json:"suggested_name,omitempty"`
	NamingAgentStarted string      `json:"naming_agent_started,omitempty"`
	HWND               uintptr     `json:"hwnd"`
	Signature          string      `json:"signature"`
	DesktopID          string      `json:"desktop_id"`
	Desktop            string      `json:"desktop"`
	Agents             watchAgents `json:"agents"`
	Phase              string      `json:"phase"`
	Reason             string      `json:"reason,omitempty"`
	Context            string      `json:"context,omitempty"`
	RootStarted        string      `json:"root_started"`
	WindowPID          uint32      `json:"window_pid"`
	WindowStarted      string      `json:"window_started"`
	WorkProcesses      int         `json:"work_processes,omitempty"`
	PendingQuestions   int         `json:"pending_questions,omitempty"`
	Working            bool        `json:"working,omitempty"`
	Owner              bool        `json:"owner,omitempty"` // OWNER: marker near the end of the screen
	Ask                bool        `json:"ask,omitempty"`   // the agent's final lines ask a question
}

type watchEntry struct {
	Pinned             bool        `json:"pinned,omitempty"`
	ParkOrigin         string      `json:"park_origin,omitempty"`
	Parked             bool        `json:"parked,omitempty"`
	Sample             watchSample `json:"window"`
	Since              time.Time   `json:"since"`
	Candidate          time.Time   `json:"-"`
	confirmedState     string
	confirmedQuestions int
	Busy               bool      `json:"-"`
	Stopped            bool      `json:"-"`
	Attention          bool      `json:"-"`
	Dismissed          bool      `json:"-"`
	Order              uint64    `json:"-"`
	Changed            time.Time `json:"changed"`
	// Transition is the feed event from the latest observe: "stopped",
	// "working" or empty. Unlike the notify result it ignores parking.
	Transition string `json:"-"`
}

type watchTracker struct {
	stable    time.Duration
	entries   map[uint32]*watchEntry
	nextOrder uint64
}

// Focus is presentation, not proof that an agent is running. Preserve the
// underlying state so leaving the window reveals any outstanding request.
func watchActiveRows(rows []watchEntry, foreground uintptr) []watchEntry {
	terminal := watchWindowClass(foreground) == "CASCADIA_HOSTING_WINDOW_CLASS"
	title := ""
	if terminal {
		title = watchWindowTitle(foreground)
	}
	return watchActiveTabRows(rows, foreground, title, terminal)
}
func watchActiveTabRows(rows []watchEntry, foreground uintptr, title string, terminal bool) []watchEntry {
	active, ok := watchForegroundSession(rows, foreground, title, terminal)
	if !ok {
		return rows
	}
	result := append([]watchEntry(nil), rows...)
	for i := range result {
		s := &result[i].Sample
		if !result[i].Parked && watchSameClickSession(*s, active.Sample) && s.State != "error" && s.Phase != "error" && s.Phase != "blocked" {
			s.Working = s.Working || s.State == "busy"
			s.Phase, s.Reason = "active", "active window"
			result[i].Stopped = false
		}
	}
	return result
}

func newWatchTracker(stable time.Duration) *watchTracker {
	return &watchTracker{stable: stable, entries: map[uint32]*watchEntry{}}
}

func (w *watchTracker) observe(s watchSample, now time.Time) (notify bool) {
	if s.Agents.Running != nil && *s.Agents.Running > 0 {
		s.Working = true
	}
	if s.Agents.Running != nil && *s.Agents.Running > 0 && s.PendingQuestions == 0 && s.State != "error" && s.State != "prompt" {
		s.State = "busy"
		if s.Phase != "error" {
			s.Phase = "working"
			s.Reason = "sub-agents running"
		}
	}
	e := w.entries[s.PID]
	if e == nil || e.Sample.Started != s.Started || e.Sample.RootStarted != s.RootStarted || e.Sample.AgentPID != s.AgentPID || e.Sample.HWND != s.HWND {
		if e != nil && e.Sample.Started == s.Started && e.Sample.RootStarted == s.RootStarted && e.Sample.HWND == s.HWND {
			// Child discovery can change without replacing the console window.
			// Reset stop tracking, but keep its place within the same group.
			e = &watchEntry{Sample: e.Sample, Order: e.Order, Parked: e.Parked, Pinned: e.Pinned, ParkOrigin: e.ParkOrigin}
		} else {
			e = &watchEntry{}
		}
		w.entries[s.PID] = e
	}
	e.Transition = ""
	defer func() {
		if notify {
			e.Transition = "stopped"
		}
		if e.Parked {
			e.Attention = false
			notify = false
		}
	}()
	old := e.Sample
	if s.TerminalTabIndex == 0 && old.TerminalTabIndex > 0 && old.RootStarted == s.RootStarted && old.HWND == s.HWND {
		s.TerminalTabIndex = old.TerminalTabIndex
		s.TerminalTabCount = old.TerminalTabCount
		s.TerminalTabName = old.TerminalTabName
	}
	if e.Order == 0 || watchPanelGroup(old) != watchPanelGroup(s) {
		w.nextOrder++
		e.Order = w.nextOrder
	}
	if e.Changed.IsZero() || old.State != s.State || old.Phase != s.Phase {
		e.Changed = now
	}
	e.Sample = s
	if s.State == "unknown" && s.PendingQuestions == 0 {
		e.Candidate = time.Time{}
		return false
	}
	oldState, oldQuestions := e.confirmedState, e.confirmedQuestions
	e.confirmedState, e.confirmedQuestions = s.State, s.PendingQuestions
	if s.completedWithoutAttention() {
		if e.Busy {
			e.Transition = "stopped"
		}
		e.Busy, e.Stopped, e.Attention = false, false, false
		e.Candidate = time.Time{}
		return false
	}
	if s.PendingQuestions > 0 {
		// A live queue is already an explicit input request, even while its
		// running footer changes. Screen stability cannot debounce this case.
		notify := oldQuestions == 0
		if notify {
			e.Dismissed = false
			e.Since = now
			e.Attention = true
		}
		e.Stopped = true
		e.Busy = s.Working
		return notify
	}
	if oldQuestions > 0 {
		e.Stopped, e.Attention, e.Dismissed = false, false, false
		e.Candidate = time.Time{}
	}
	if s.State == "prompt" {
		// An explicit input request may retain a live spinner or timer.
		// Waiting for screen stability would hide the request indefinitely.
		notify := oldState != "prompt"
		if notify {
			e.Since = now
			e.Dismissed = false
			e.Attention = true
		}
		e.Stopped = true
		e.Candidate = time.Time{}
		return notify
	}
	if s.State == "busy" || s.Phase == "background" {
		// Background work still counts as running: not a stop, no alert. It
		// sets Busy so a later genuine idle still notifies like any finish.
		if e.Stopped {
			e.Transition = "working"
		}
		e.Busy, e.Stopped = true, false
		e.Attention = false
		e.Candidate = time.Time{}
		return false
	}
	if s.State != "idle" && s.State != "prompt" && s.State != "error" {
		e.Candidate = time.Time{}
		e.Stopped = false
		e.Attention = false
		return false
	}
	if e.Stopped {
		return false
	}
	if e.Candidate.IsZero() || old.State != s.State || old.Signature != s.Signature {
		e.Candidate = now
		return false
	}
	if now.Sub(e.Candidate) < w.stable {
		return false
	}
	e.Stopped, e.Since = true, e.Candidate
	e.Dismissed = false
	notify = e.Busy
	e.Attention = notify
	e.Busy = false
	return notify
}

func (w *watchTracker) dismiss(pid uint32) {
	if e := w.entries[pid]; e != nil {
		e.Dismissed = true
		e.Attention = false
	}
}

func (w *watchTracker) rememberTerminalTab(s watchSample, tabIndex, tabCount int, tabName string) {
	if tabIndex <= 0 {
		return
	}
	if e := w.entries[s.PID]; e != nil && watchSameClickSession(e.Sample, s) {
		e.Sample.TerminalTabIndex = tabIndex
		e.Sample.TerminalTabCount = tabCount
		e.Sample.TerminalTabName = tabName
	}
}

func watchCanPark(s watchSample) bool {
	return s.PID != 0
}

func (s watchSample) completedWithoutAttention() bool {
	return s.Tool == "codex" && s.Phase == "finished" && s.State == "idle" && s.PendingQuestions == 0 && !s.Working && !s.Owner && !s.Ask
}

func (w *watchTracker) togglePark(s watchSample) bool {
	e := w.entries[s.PID]
	if e == nil || e.Pinned || !watchSameClickSession(s, e.Sample) || (!e.Parked && !watchCanPark(e.Sample)) {
		return false
	}
	e.Parked = !e.Parked
	e.Attention = !e.Parked && e.Stopped
	return true
}

// renameParked updates only a parked row's title and names. Its last known
// state stays as it was, because the screen is not read while parked.
func (w *watchTracker) renameParked(s watchSample) {
	e := w.entries[s.PID]
	if e == nil || !e.Parked || !watchSameClickSession(e.Sample, s) {
		return
	}
	e.Sample.Title, e.Sample.Name, e.Sample.FullName = s.Title, s.Name, s.FullName
	e.Sample.NameWarning, e.Sample.SuggestedName = s.NameWarning, s.SuggestedName
}

func (w *watchTracker) prune(alive map[uint32]bool) (gone []watchSample) {
	for pid, e := range w.entries {
		if !alive[pid] {
			gone = append(gone, e.Sample)
			delete(w.entries, pid)
		}
	}
	return gone
}

func (w *watchTracker) rows() []watchEntry {
	rows := []watchEntry{}
	for _, e := range w.entries {
		if e.Stopped && !e.Dismissed && !e.Parked {
			rows = append(rows, *e)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Order < rows[j].Order })
	return rows
}

// Group priority changes only when the session changes group. Within a group,
// arrival order stays stable through state, age and screen-content updates.
func watchPanelGroup(s watchSample) int {
	if s.State == "error" || s.Phase == "error" {
		return 1
	}
	if s.State == "prompt" || s.Phase == "waiting" || s.Phase == "question" || s.Phase == "review" {
		return 0
	}
	if s.Phase == "finished" {
		return 2
	}
	if s.State == "busy" || s.Phase == "working" || s.Phase == "background" {
		return 3
	}
	return 4 // idle/check and unavailable belong below confirmed states
}

func (w *watchTracker) panelRows() []watchEntry {
	rows := []watchEntry{}
	for _, e := range w.entries {
		if e.Order > 0 && !e.Dismissed {
			rows = append(rows, *e)
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := watchPanelGroup(rows[i].Sample), watchPanelGroup(rows[j].Sample)
		if a != b {
			return a < b
		}
		return rows[i].Order < rows[j].Order
	})
	return rows
}
