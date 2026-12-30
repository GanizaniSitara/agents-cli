//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unsafe"

	"golang.org/x/sys/windows"
)

func watchPanelRenderKey(rows []watchEntry, summaries []watchPanelSummary, offset, capacity int, desktop string, stopped, unknown int, tick int64) string {
	// Include every painted value and target identity, not just state/PID.
	// Screen hashes are not painted; animation alone must remain cheap.
	paintRows := append([]watchEntry(nil), rows...)
	renameStatus := make([]string, len(rows))
	for i := range paintRows {
		renameStatus[i] = watcherRenames.status(rows[i].Sample)
		paintRows[i].Sample.Signature = ""
		paintRows[i].Sample.MasterCompletion = ""
		paintRows[i].Sample.MasterPrompt = ""
		paintRows[i].Sample.MasterLines = nil
		paintRows[i].Sample.TerminalTabIndex = 0
		paintRows[i].Sample.TerminalTabCount = 0
		paintRows[i].Sample.TerminalTabName = ""
	}
	b, _ := json.Marshal(struct {
		Rows             []watchEntry
		Summaries        []watchPanelSummary
		Offset, Capacity int
		Desktop          string
		Stopped, Unknown int
		Tick             int64
		RenameStatus     []string
	}{paintRows, summaries, offset, capacity, desktop, stopped, unknown, tick, renameStatus})
	return string(b)
}

const watchNoticeHeight = 24

func panelRowHeight(compact bool) int {
	if compact {
		return 36
	}
	return watchRowHeight
}

func watchPanelHeight(visibleRows, summaryCount, rowHeight int, hasNotice bool) int32 {
	h := int32(34 + visibleRows*rowHeight + summaryCount*28)
	if hasNotice {
		h += watchNoticeHeight
	}
	return h
}

// watchHeaderDragArea reports whether a client-coordinate point in the 360x34
// panel header should hit HTCAPTION for native Windows window dragging instead
// of one of the four header action buttons. Buttons keep full header height
// (0..33) so screen-edge clicks work; dragging past the click threshold on a
// button still promotes into native window move.
func watchHeaderDragArea(x, y int) bool {
	if x < 0 || x >= 360 || y < 0 || y >= 34 {
		return false
	}
	switch {
	case x >= 96 && x < 168: // Recents
		return false
	case x >= 168 && x < 236: // Shelf + count badge
		return false
	case x >= 245 && x < 316: // Settings
		return false
	case x >= 316 && x < 360: // Hide (keeps top-right corner Fitts target)
		return false
	default:
		return true
	}
}

func watchActionNotice(outcome string) string {
	switch outcome {
	case "", "activation-requested", "terminal-selected":
		return ""
	case "window-closed":
		return "Window closed before activation"
	case "root-process-changed":
		return "Session process changed; wait for refresh"
	case "window-owner-changed":
		return "Window owner changed; wait for refresh"
	case "session-identity-changed":
		return "Session changed; click again"
	case "session-no-longer-eligible":
		return "Session no longer waiting"
	case "window-cloaked":
		return "Window hidden on another desktop"
	case "window-cloaked-after-move":
		return "Window stayed hidden after desktop move"
	case "desktop-move-failed":
		return "Could not move window to this desktop"
	case "foreground-disabled":
		return "Focus disabled in Settings"
	case "focus-refused":
		return "Windows refused focus; click again"
	case "terminal-tab-not-found":
		return "Opened Terminal (tab not uniquely matched)"
	case "terminal-tab-ambiguous":
		return "Opened Terminal (duplicate tab titles)"
	case "terminal-tab-timeout":
		return "Opened Terminal (tab lookup timed out)"
	case "terminal-tab-title-empty", "terminal-tab-count-unavailable", "terminal-tab-not-selectable",
		"terminal-accessibility-unavailable", "terminal-accessibility-architecture",
		"terminal-helper-unavailable", "terminal-helper-failed":
		return "Opened Terminal (tab selection unavailable)"
	case "terminal-console-changed", "terminal-tab-changed":
		return "Terminal window changed; click again"
	case "terminal-tab-selection-failed", "terminal-tab-selection-unconfirmed":
		return "Terminal refused tab switch; click again"
	case "terminal-selector-unavailable":
		return "Terminal selector unavailable"
	case "summary-not-selectable":
		return "Desktop unknown; switch manually"
	case "release-without-press":
		return "Click not registered; click again"
	default:
		return "Could not activate: " + outcome
	}
}

type watchPanelFrame struct {
	IncludeErrors bool
	Compact       bool
	Rows          []watchEntry
	Summaries     []watchPanelSummary
	Offset        int
	Menu          bool
	Generation    uint64
	PanelTop      int32
}

type watchPanelPress struct {
	Trigger    string
	Active     bool
	Kind       string
	X, Y       int
	Screen     watchPoint
	RowIndex   int
	Row        watchEntry
	Summary    watchPanelSummary
	Time       time.Time
	Generation uint64
	PanelTop   int32
}

func newWatchPanelFrame(rows []watchEntry, summaries []watchPanelSummary, offset, capacity int, menu bool) watchPanelFrame {
	if offset < 0 || offset > len(rows) {
		offset = 0
	}
	end := offset + capacity
	if end > len(rows) {
		end = len(rows)
	}
	return watchPanelFrame{Rows: append([]watchEntry(nil), rows[offset:end]...), Summaries: append([]watchPanelSummary(nil), summaries...), Offset: offset, Menu: menu}
}

func (f watchPanelFrame) hit(x, y int) watchPanelPress {
	p := watchPanelPress{X: x, Y: y, RowIndex: -1, Generation: f.Generation, PanelTop: f.PanelTop}
	if x < 0 || x >= 360 || y < 0 {
		return p
	}
	switch {
	case y < 34:
		p.Kind = "header"
	case f.Menu:
		p.Kind = "menu"
	case (y-34)/panelRowHeight(f.Compact) < len(f.Rows):
		i := (y - 34) / panelRowHeight(f.Compact)
		p.Kind, p.Row, p.RowIndex = "row", f.Rows[i], f.Offset+i
	default:
		if i := watchPanelSummaryIndex(y, len(f.Rows), len(f.Rows), len(f.Summaries), panelRowHeight(f.Compact)); i >= 0 {
			p.Kind, p.Summary = "summary", f.Summaries[i]
		}
	}
	p.Active = p.Kind != ""
	return p
}

func watchRowLabel(s watchSample) string { return firstNonEmpty(s.Name, s.Title, fmt.Sprint(s.PID)) }

func watchRowDescription(s watchSample) string {
	if status := watcherRenames.status(s); status != "" {
		return status
	}
	if s.SuggestedName != "" {
		return "Suggested: " + s.SuggestedName
	}
	if watchCanReviewName(s) && watchGenericTitle(s.Session) {
		return "Unnamed session - right-click to rename"
	}
	return watchRowLabel(s)
}

type watchTargetState struct {
	Exists, RootAlive bool
	RootStarted       time.Time
	WindowPID         uint32
	WindowStarted     time.Time
	WindowTitle       string
}

func watchWindowTitle(hwnd uintptr) string {
	var title [1024]uint16
	watchUser.NewProc("GetWindowTextW").Call(hwnd, uintptr(unsafe.Pointer(&title[0])), uintptr(len(title)))
	return windows.UTF16ToString(title[:])
}

func watchWindowPID(hwnd uintptr) uint32 {
	var pid uint32
	watchUser.NewProc("GetWindowThreadProcessId").Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid
}

func watchReadTarget(s watchSample) watchTargetState {
	exists, _, _ := watchUser.NewProc("IsWindow").Call(s.HWND)
	pid := watchWindowPID(s.HWND)
	return watchTargetState{Exists: exists != 0, RootAlive: isAlive(s.PID), RootStarted: startTime(s.PID), WindowPID: pid, WindowStarted: startTime(pid), WindowTitle: watchWindowTitle(s.HWND)}
}

func watchComparableTitle(s string) string {
	s = strings.TrimSpace(strings.TrimLeftFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(`/\:.`, r)
	}))
	for _, suffix := range []string{" - Task Complete", " - Action Required", " - Task failed"} {
		if len(s) > len(suffix) && strings.EqualFold(s[len(s)-len(suffix):], suffix) {
			s = strings.TrimSpace(s[:len(s)-len(suffix)])
			break
		}
	}
	return s
}

func watchTargetProblem(s watchSample, state watchTargetState) string {
	if !state.Exists {
		return "window-closed"
	}
	if !state.RootAlive || state.RootStarted.IsZero() || s.RootStarted == "" || state.RootStarted.Format(time.RFC3339Nano) != s.RootStarted {
		return "root-process-changed"
	}
	if state.WindowPID == 0 || state.WindowPID != s.WindowPID || state.WindowStarted.IsZero() || state.WindowStarted.Format(time.RFC3339Nano) != s.WindowStarted {
		return "window-owner-changed"
	}
	return ""
}

func watchSameClickSession(pressed, current watchSample) bool {
	return pressed.PID == current.PID && pressed.RootStarted == current.RootStarted && pressed.HWND == current.HWND && pressed.AgentPID == current.AgentPID
}

func watchDoubleSelection(previous, current watchPanelPress, interval time.Duration, width, height int32) bool {
	if previous.Time.IsZero() || current.Time.Before(previous.Time) || current.Time.Sub(previous.Time) > interval || !watchSameClickSession(previous.Row.Sample, current.Row.Sample) {
		return false
	}
	dx, dy := current.Screen.X-previous.Screen.X, current.Screen.Y-previous.Screen.Y
	return dx >= -width/2 && dx <= width/2 && dy >= -height/2 && dy <= height/2
}

type watchClickRecord struct {
	Trigger                string     `json:"trigger,omitempty"`
	BoundsBefore           *watchRect `json:"bounds_before,omitempty"`
	BoundsAfter            *watchRect `json:"bounds_after,omitempty"`
	WasMinimized           bool       `json:"was_minimized,omitempty"`
	Time                   time.Time  `json:"time"`
	PressTime              time.Time  `json:"press_time"`
	Y                      int        `json:"y"`
	ReleaseY               int        `json:"release_y"`
	ScreenY                int32      `json:"screen_y"`
	RowIndex               int        `json:"row_index"`
	Label                  string     `json:"label"`
	PID                    uint32     `json:"pid"`
	HWND                   uintptr    `json:"hwnd"`
	WindowTitle            string     `json:"window_title"`
	SampleTitle            string     `json:"sample_title"`
	CaptionMatchesSample   bool       `json:"caption_matches_sample"`
	Source                 string     `json:"source"`
	RootStarted            string     `json:"root_started"`
	LiveRootStarted        string     `json:"live_root_started"`
	WindowPID              uint32     `json:"window_pid"`
	ExpectedWindowPID      uint32     `json:"expected_window_pid"`
	WindowStarted          string     `json:"window_started"`
	ExpectedWindowStarted  string     `json:"expected_window_started"`
	Outcome                string     `json:"outcome"`
	ActivationRequested    bool       `json:"activation_requested"`
	SetForegroundSucceeded bool       `json:"set_foreground_succeeded"`
	ForegroundAfter        uintptr    `json:"foreground_after"`
	ForegroundTitle        string     `json:"foreground_title"`
	ForegroundPID          uint32     `json:"foreground_pid"`
	PaintGeneration        uint64     `json:"paint_generation"`
	PaintedPanelTop        int32      `json:"painted_panel_top"`
}

func (a *watchApp) logClick(p watchPanelPress, releaseY int, state watchTargetState, outcome string, attempted, succeeded bool) {
	foreground, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
	a.queueClickRecord(watchClickRecord{
		Trigger: p.Trigger,
		Time:    time.Now(), PressTime: p.Time,
		Y: p.Y, ReleaseY: releaseY, ScreenY: p.Screen.Y, RowIndex: p.RowIndex,
		Label: watchRowLabel(p.Row.Sample), PID: p.Row.Sample.PID, HWND: p.Row.Sample.HWND,
		WindowTitle: state.WindowTitle, SampleTitle: p.Row.Sample.Title,
		CaptionMatchesSample: strings.EqualFold(watchComparableTitle(p.Row.Sample.Title), watchComparableTitle(state.WindowTitle)),
		Source:               p.Row.Sample.Source,
		RootStarted:          p.Row.Sample.RootStarted, LiveRootStarted: state.RootStarted.Format(time.RFC3339Nano),
		WindowPID: state.WindowPID, ExpectedWindowPID: p.Row.Sample.WindowPID,
		WindowStarted: state.WindowStarted.Format(time.RFC3339Nano), ExpectedWindowStarted: p.Row.Sample.WindowStarted,
		Outcome: outcome, ActivationRequested: attempted, SetForegroundSucceeded: succeeded,
		ForegroundAfter: foreground, ForegroundTitle: watchWindowTitle(foreground), ForegroundPID: watchWindowPID(foreground),
		PaintGeneration: p.Generation, PaintedPanelTop: p.PanelTop,
	})
}

const watchClickLogLimit = 256 * 1024

// marshalClickRecord bounds and encodes one click record. Pure CPU: safe on any
// thread, including the panel thread.
func marshalClickRecord(record watchClickRecord) ([]byte, error) {
	bound := func(s string) string {
		r := []rune(s)
		if len(r) > 512 {
			r = r[:512]
		}
		return string(r)
	}
	record.Label, record.WindowTitle, record.SampleTitle, record.ForegroundTitle = bound(record.Label), bound(record.WindowTitle), bound(record.SampleTitle), bound(record.ForegroundTitle)
	b, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// appendClickLine appends one encoded record to clicks.jsonl, rotating the log
// at the size bound. Filesystem I/O: only ever called from the background
// output writer, never from the panel thread.
func appendClickLine(dir string, b []byte) error {
	path := filepath.Join(dir, "clicks.jsonl")
	if info, err := os.Stat(path); err == nil && info.Size()+int64(len(b)) > watchClickLogLimit {
		previous := filepath.Join(dir, "clicks.previous.jsonl")
		_ = os.Remove(previous)
		if err := os.Rename(path, previous); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(b)
	return err
}

func watchAppendClick(dir string, record watchClickRecord) error {
	b, err := marshalClickRecord(record)
	if err != nil {
		return err
	}
	return appendClickLine(dir, b)
}

// queueClickRecord records a click without filesystem I/O on the caller's
// thread: the background output writer appends it to clicks.jsonl on its next
// flush. A blocked disk must never stall the panel thread mid-drag.
// Without an output writer (tests, early startup) it falls back to the
// synchronous append so the record is not lost.
func (a *watchApp) queueClickRecord(record watchClickRecord) {
	if a.output == nil {
		_ = watchAppendClick(a.dir, record)
		return
	}
	if b, err := marshalClickRecord(record); err == nil {
		a.output.queueClick(b)
	}
}
