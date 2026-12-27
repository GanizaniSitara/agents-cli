//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var watchUser = windows.NewLazySystemDLL("user32.dll")
var watchGDI = windows.NewLazySystemDLL("gdi32.dll")
var panelThemeDLL = windows.NewLazySystemDLL("uxtheme.dll")

func watchShowRecents(owner uintptr, dir string) {
	filter := feedFilter{events: map[string]bool{"ended": true}}
	events, err := feedHistory(filepath.Join(dir, "events.jsonl"), filter, 0, 12)
	if err != nil {
		watchShelfOwnedMessage(owner, err.Error(), false)
		return
	}
	menu, _, _ := watchUser.NewProc("CreatePopupMenu").Call()
	if menu == 0 {
		return
	}
	defer watchUser.NewProc("DestroyMenu").Call(menu)
	add := func(flags, id uintptr, label string) {
		watchUser.NewProc("AppendMenuW").Call(menu, flags, id, uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(label))))
	}
	add(1, 0, "Recents — select a session to reopen")
	entries, _ := shelfRead(dir)
	saved := make(map[int]string)
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		stamp := e.Time
		if at, err := time.Parse(time.RFC3339, stamp); err == nil {
			stamp = at.Local().Format("02 Jan 15:04")
		}
		name := firstNonEmpty(e.Name, e.Ticket, fmt.Sprintf("PID %d", e.PID))
		label := fmt.Sprintf("%s    %s    %s", stamp, name, e.Tool)
		saved[i] = recentShelfMatch(e, entries)
		var flags uintptr
		if e.Reopen == nil && saved[i] == "" {
			switch e.Tool {
			case "codex", "claude", "vibe", "copilot", "opencode", "agy":
				label += "  — find on disk…"
			default:
				flags = 1
				label += "  — unsupported harness"
			}
		}
		add(flags, uintptr(i+1), label)
	}
	if len(events) == 0 {
		add(1, 0, "No recently closed sessions.")
	}
	point := watchPoint{96, 34}
	watchUser.NewProc("ClientToScreen").Call(owner, uintptr(unsafe.Pointer(&point)))
	selected, _, _ := watchUser.NewProc("TrackPopupMenu").Call(menu, 0x102, uintptr(point.X), uintptr(point.Y), 0, owner, 0)
	if selected == 0 || selected > uintptr(len(events)) {
		return
	}
	i := int(selected) - 1
	if saved[i] != "" {
		err = shelfResume(dir, saved[i])
	} else if events[i].Reopen == nil {
		err = recentFromDisk(owner, dir, events[i])
	} else {
		err = reopenRecent(dir, events[i])
	}
	if err != nil {
		watchShelfOwnedMessage(owner, err.Error(), false)
	}
}

const watchRowHeight = 56
const watchSettingsRowHeight = 36

type watchRect struct{ Left, Top, Right, Bottom int32 }
type watchPoint struct{ X, Y int32 }
type watchMessage struct {
	HWND           uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	Point          watchPoint
	Private        uint32
}
type watchClass struct {
	Size, Style                        uint32
	Proc                               uintptr
	ClassExtra, WindowExtra            int32
	Instance, Icon, Cursor, Background uintptr
	Menu, Name                         *uint16
	IconSmall                          uintptr
}
type watchPaint struct {
	DC                 uintptr
	Erase              int32
	Rect               watchRect
	Restore, IncUpdate int32
	Reserved           [32]byte
}

func watchPanel(a *watchApp) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	bufferInit, _, _ := panelThemeDLL.NewProc("BufferedPaintInit").Call()
	if bufferInit == 0 {
		defer panelThemeDLL.NewProc("BufferedPaintUnInit").Call()
	}
	defer watchCancelPulse()
	defer a.foregroundLift.release(watchLiftIdentity, watchSetLift)
	instance, _, _ := k32.NewProc("GetModuleHandleW").Call(0)
	name := windows.StringToUTF16Ptr("AgentsCLIWatchPanel")
	settings := a.currentSettings()
	theme := loadWatchTheme(a.dir)
	var prefs watchPreferences
	autostart := watchAutostartResult{}
	autostartBusy := true
	autostartResults := make(chan watchAutostartResult, 1)
	go func() { autostartResults <- watchAutostartQuery(a.dir, "status") }()
	monitors := watchMonitors()
	desktops := a.desktopList()
	shellUpdates := make(chan watchShellUpdate, 1)
	stoppedCount := 0
	unknownCount := 0
	lastCount := -1
	lastRender := ""
	var lastRowKeys []string
	var lastHeader string
	var lastClock int64
	offset := 0
	var hwnd uintptr
	type desktopResult struct {
		target     string
		press      watchPanelPress
		y          int
		generation uint64
		err        error
	}
	desktopDone := make(chan desktopResult, 1)
	switching := false
	desktopProblem := ""
	actionNotice := ""
	var actionNoticeUntil time.Time
	goDesktop := func(target string, p watchPanelPress, y int) {
		if switching || target == "" {
			return
		}
		switching = true
		desktopProblem = ""
		a.selectionID++
		r := desktopResult{target: target, press: p, y: y, generation: a.selectionID}
		window := hwnd
		go func() {
			exe, err := os.Executable()
			if err == nil {
				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, exe, "_switch-clicked-desktop", target)
				cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
				err = cmd.Run()
			}
			r.err = err
			desktopDone <- r
			watchUser.NewProc("PostMessageW").Call(window, 0x8003, 0, 0)
		}()
	}
	terminalRequests := make(chan watchTerminalRequest, 1)
	terminalResults := make(chan watchTerminalResult, 1)
	terminalContext, cancelTerminal := context.WithCancel(context.Background())
	defer cancelTerminal()
	nameRequests := make(chan watchSample)
	shelfRequests := make(chan struct{ action, input string })
	go func() {
		for {
			select {
			case <-terminalContext.Done():
				return
			case request := <-shelfRequests:
				var err error
				if request.action == "ui" {
					err = watchShelfHelper(terminalContext, a.dir, request.action, request.input)
				} else {
					err = watchShelfAction(a.dir, request.action, "", request.input)
				}
				a.mu.Lock()
				if err != nil {
					a.shelfProblem = err.Error()
				} else {
					a.shelfProblem = ""
				}
				a.mu.Unlock()
				a.refreshShelfPending()
			}
		}
	}()
	go func() {
		a.refreshShelfPending()
		timer := time.NewTicker(10 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-terminalContext.Done():
				return
			case <-timer.C:
				a.refreshShelfPending()
				entries, err := shelfRead(a.dir)
				if err != nil {
					continue
				}
				for _, entry := range entries {
					if entry.State == "pending" || entry.State == "preparing" {
						ctx, cancel := context.WithTimeout(terminalContext, 25*time.Second)
						_ = watchShelfHelper(ctx, a.dir, "tick", "")
						cancel()
						break
					}
				}
			}
		}
	}()
	go func() {
		for {
			select {
			case <-terminalContext.Done():
				return
			case sample := <-nameRequests:
				watchReviewName(terminalContext, a.dir, sample)
			}
		}
	}()
	a.ui.step("panel.start")
	go a.monitorPanel(terminalContext)
	shortcutProblem := ""
	firstRowProblem := ""
	unregisterShortcut := func(id uintptr) { watchUser.NewProc("UnregisterHotKey").Call(hwnd, id) }
	registerShortcut := func(id, modifiers, key uintptr) bool {
		ok, _, _ := watchUser.NewProc("RegisterHotKey").Call(hwnd, id, modifiers, key)
		return ok != 0
	}
	applyShortcuts := func() {
		shortcutProblem = watchRegisterShortcuts(settings.Shortcuts, registerShortcut, unregisterShortcut)
		a.recordShortcut("numbered", watchShortcutChoice(settings.Shortcuts), shortcutProblem)
	}
	applyFirstRowShortcut := func() {
		firstRowProblem = watchRegisterFirstRowShortcut(settings.FirstRowShortcut, registerShortcut, unregisterShortcut)
		a.recordShortcut("first_row", watchFirstRowChoice(settings.FirstRowShortcut), firstRowProblem)
	}
	parkProblem, renameProblem := "", ""
	applyParkShortcut := func() {
		parkProblem = watchRegisterActionShortcut(watchParkHotkey, settings.ParkShortcut, "P", registerShortcut, unregisterShortcut)
		a.recordShortcut("park", watchActionShortcutChoice(settings.ParkShortcut, "P"), parkProblem)
	}
	applyRenameShortcut := func() {
		renameProblem = watchRegisterActionShortcut(watchRenameHotkey, settings.RenameShortcut, "R", registerShortcut, unregisterShortcut)
		a.recordShortcut("rename", watchActionShortcutChoice(settings.RenameShortcut, "R"), renameProblem)
	}
	var rows []watchEntry
	var summaries []watchPanelSummary
	var painted watchPanelFrame
	var pressed watchPanelPress
	var previousSelection watchPanelPress
	var pendingShortcut watchPanelPress
	pendingFirstRow := false
	var firstRowForeground uintptr
	var attentionCycle watchAttentionCycle
	dragging := false
	popupOpen := false
	var dragStart watchPoint
	var prevDragForeground uintptr
	capacity := 1
	currentDesktop := a.currentDesktop()
	foregroundTarget := func() (watchEntry, bool) {
		foreground, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
		title := watchWindowTitle(foreground)
		terminal := watchWindowClass(foreground) == "CASCADIA_HOSTING_WINDOW_CLASS"
		a.mu.Lock()
		all := a.tracker.panelRows()
		a.mu.Unlock()
		row, ok := watchForegroundSession(all, foreground, title, terminal)
		return row, ok && watchDesktopSelectable(row.Sample.DesktopID, currentDesktop)
	}
	var tray watchTrayData
	resize := func() {
		if pressed.Active || dragging || popupOpen {
			return
		} // keep the panel still through mouse-up
		area := watchPositionMonitor(monitors, settings).Work
		n := len(rows)
		availHeight := area.Bottom - area.Top
		if actionNotice != "" {
			availHeight -= watchNoticeHeight
		}
		capacity = watchPanelCapacity(availHeight, len(summaries), panelRowHeight(settings.CompactMode))
		if n > capacity {
			n = capacity
		}
		maxOffset := len(rows) - capacity
		if maxOffset < 0 {
			maxOffset = 0
		}
		if offset > maxOffset {
			offset = maxOffset
		}
		height := watchPanelHeight(n, len(summaries), panelRowHeight(settings.CompactMode), actionNotice != "")
		width := int32(360)
		flags := uintptr(0x10)
		if !settings.Hidden {
			flags |= 0x40
		}
		position := watchPanelPosition(area, width, height, settings.Position)
		watchUser.NewProc("SetWindowPos").Call(hwnd, ^uintptr(0), uintptr(position.X), uintptr(position.Y), uintptr(width), uintptr(height), flags)
		watchUser.NewProc("InvalidateRect").Call(hwnd, 0, 0)
	}
	setNotice := func(text string) {
		if actionNotice == text && (text == "" || !actionNoticeUntil.IsZero()) {
			if text != "" {
				actionNoticeUntil = time.Now().Add(6 * time.Second)
			}
			return
		}
		actionNotice = text
		if text != "" {
			actionNoticeUntil = time.Now().Add(6 * time.Second)
		} else {
			actionNoticeUntil = time.Time{}
		}
		lastRender = ""
		resize()
	}
	restoreDragFocus := func() {
		fg := prevDragForeground
		prevDragForeground = 0
		if fg == 0 || fg == hwnd {
			return
		}
		exists, _, _ := watchUser.NewProc("IsWindow").Call(fg)
		if exists == 0 {
			return
		}
		cur, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
		if cur == hwnd {
			watchUser.NewProc("SetForegroundWindow").Call(fg)
		}
	}
	finishDrag := func() {
		if !dragging {
			return
		}
		dragging = false
		var rect watchRect
		watchUser.NewProc("GetWindowRect").Call(hwnd, uintptr(unsafe.Pointer(&rect)))
		if rect.Left == dragStart.X && rect.Top == dragStart.Y {
			return
		}
		oldMonitor := settings.Monitor
		monitors = watchMonitors()
		settings.Position = &watchPoint{rect.Left, rect.Top}
		dest := watchWindowMonitor(hwnd, monitors, settings)
		settings.Monitor = dest.Device
		a.persistSettings(settings)
		painted.PanelTop = rect.Top
		clamped := watchPanelPosition(dest.Work, 360, rect.Bottom-rect.Top, settings.Position)
		if clamped.X != rect.Left || clamped.Y != rect.Top || settings.Monitor != oldMonitor {
			resize()
		}
	}
	primaryMouseDown := func() bool {
		vk := uintptr(1) // VK_LBUTTON
		if swapped, _, _ := watchUser.NewProc("GetSystemMetrics").Call(23); swapped != 0 {
			vk = 2 // VK_RBUTTON when mouse buttons are swapped
		}
		state, _, _ := watchUser.NewProc("GetAsyncKeyState").Call(vk)
		return state&0x8000 != 0
	}
	beginNativeDrag := func(lp uintptr) uintptr {
		if fg, _, _ := watchUser.NewProc("GetForegroundWindow").Call(); fg != 0 && fg != hwnd {
			prevDragForeground = fg
		}
		var rect watchRect
		watchUser.NewProc("GetWindowRect").Call(hwnd, uintptr(unsafe.Pointer(&rect)))
		dragStart = watchPoint{rect.Left, rect.Top}
		dragging = true
		a.ui.step("idle")
		r, _, _ := watchUser.NewProc("DefWindowProcW").Call(hwnd, 0xA1, 2, lp)
		finishDrag()
		restoreDragFocus()
		return r
	}
	brush, _, _ := watchGDI.NewProc("CreateSolidBrush").Call(theme.colour(theme.Background))
	defer watchGDI.NewProc("DeleteObject").Call(brush)
	fontHeight := int32(-15)
	inputFont, _, _ := watchGDI.NewProc("CreateFontW").Call(uintptr(fontHeight), 0, 0, 0, 700, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("Segoe UI"))))
	defer watchGDI.NewProc("DeleteObject").Call(inputFont)
	preferenceRows := func() []watchPreference {
		var result []watchPreference
		add := func(group, label, words, value string, change func()) {
			result = append(result, watchPreference{group, label, words, value, change})
		}
		toggle := func(group, label, words string, flag *bool, inverse bool, after func()) {
			value := "Off"
			if *flag != inverse {
				value = "On"
			}
			add(group, label, words, value, func() {
				*flag = !*flag
				if after != nil {
					after()
				}
				a.persistSettings(settings)
				resize()
			})
		}
		toggle("Navigation", "Skip sessions with errors", "next session quota credits limit rotation", &settings.IncludeErrorSessions, true, nil)
		toggle("Navigation", "Bring selected window forward", "foreground focus", &settings.DisableForeground, true, func() {
			if settings.DisableForeground {
				a.foregroundLift.release(watchLiftIdentity, watchSetLift)
			}
		})
		toggle("Navigation", "Move pointer on shortcut", "mouse", &settings.MovePointerOnShortcut, false, nil)
		for _, desktop := range desktops {
			d := desktop
			value := "Off"
			if d.ID == currentDesktop {
				add("Navigation", "Include "+d.Name, "desktop", "Current desktop", nil)
				continue
			}
			if settings.includedDesktops()[d.ID] {
				value = "On"
			}
			add("Navigation", "Include "+d.Name, "desktop", value, func() { settings.toggleDesktop(d.ID); a.persistSettings(settings); resize() })
		}
		binding := func(label, value, problem string, change func()) {
			if problem != "" {
				value += " (" + problem + ")"
			}
			add("Shortcuts", label, "hotkey binding keyboard", value, func() { change(); a.persistSettings(settings); resize() })
		}
		binding("Numbered rows", watchShortcutChoice(settings.Shortcuts), shortcutProblem, func() { settings.Shortcuts = watchNextShortcut(settings.Shortcuts); applyShortcuts() })
		binding("Next session", watchFirstRowChoice(settings.FirstRowShortcut), firstRowProblem, func() {
			settings.FirstRowShortcut = watchNextFirstRowShortcut(settings.FirstRowShortcut)
			applyFirstRowShortcut()
		})
		binding("Park active session", watchActionShortcutChoice(settings.ParkShortcut, "P"), parkProblem, func() {
			settings.ParkShortcut = watchNextActionShortcut(settings.ParkShortcut, "P")
			applyParkShortcut()
		})
		binding("Rename active session", watchActionShortcutChoice(settings.RenameShortcut, "R"), renameProblem, func() {
			settings.RenameShortcut = watchNextActionShortcut(settings.RenameShortcut, "R")
			applyRenameShortcut()
		})
		toggle("Appearance", "Compact rows", "density compact mode", &settings.CompactMode, false, nil)
		toggle("Appearance", "Blink selected window", "pulse selection", &settings.DisableSelectionBlink, true, watchCancelPulse)
		add("Appearance", "Blink area", "pulse selection", watchPulseStyle(settings.SelectionBlinkStyle), func() {
			settings.SelectionBlinkStyle = watchNextPulseStyle(settings.SelectionBlinkStyle)
			watchCancelPulse()
			a.persistSettings(settings)
		})
		add("Appearance", "Reset panel location", "monitor placement position", "Reset", func() { settings.Position = nil; a.persistSettings(settings); resize() })
		toggle("General", "Suggest session names", "naming", &settings.SuggestSessionNames, false, nil)
		toggle("General", "Interrupt policy block once", "ctrl+c", &settings.InterruptPolicyBlock, false, nil)
		startup := "Off"
		if autostart.Enabled {
			startup = "On"
		}
		if autostartBusy {
			startup = "Checking…"
		} else if autostart.Error != "" {
			startup = autostart.Error
		}
		add("General", "Start with Windows", "startup autostart", startup, func() {
			if autostartBusy {
				return
			}
			autostartBusy = true
			mode := "enable"
			if autostart.Enabled {
				mode = "disable"
			}
			go func() { autostartResults <- watchAutostartQuery(a.dir, mode) }()
		})
		add("General", "Help", "guide", "Open", func() {
			if err := openWatchHelp(); err != nil {
				watchUser.NewProc("MessageBoxW").Call(hwnd, uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(err.Error()))), uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("Watcher help"))), 0x10)
			}
		})
		return result
	}
	proc := syscall.NewCallback(func(window uintptr, msg uint32, wp, lp uintptr) uintptr {
		leave := a.ui.enter(fmt.Sprintf("message.%x", msg))
		defer leave()
		switch msg {
		case 0x8003:
			var r desktopResult
			select {
			case r = <-desktopDone:
			default:
				return 0
			}
			switching = false
			if r.err != nil {
				desktopProblem = "Desktop switch failed"
			} else if r.generation == a.selectionID {
				a.acceptDesktopState(watchBatch{CurrentDesktop: r.target, Desktops: desktops})
				if r.press.Kind == "row" {
					a.activateWatchRow(r.press, r.y, theme)
				}
			}
			watchUser.NewProc("InvalidateRect").Call(window, 0, 0)
			return 0
		case 0x4a: // WM_COPYDATA: identity-checked, idempotent park/unpark
			return a.receiveSessionAction(lp)
		case 0x8002: // terminal helper completed; never block the UI on UIA
			select {
			case result := <-terminalResults:
				request := result.Request
				if request.Generation != a.selectionID {
					return 0 // a newer explicit selection supersedes this one
				}
				if result.Problem != "" {
					a.logClick(request.Press, request.ReleaseY, watchReadTarget(request.Press.Row.Sample), result.Problem, false, false)
					if request.Press.Trigger == "first-row-shortcut" && !pendingShortcut.Active && !prefs.visible && !pressed.Active && !dragging && (result.Problem == "terminal-tab-not-found" || result.Problem == "terminal-tab-ambiguous") {
						foreground, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
						if foreground == firstRowForeground {
							var activePID uint32
							if row, ok := foregroundTarget(); ok {
								activePID = row.Sample.PID
							}
							if next, ok := attentionCycle.nextAfterFailure(painted, currentDesktop, activePID, foreground); ok {
								next.Time, next.Trigger = time.Now(), request.Press.Trigger
								pendingShortcut, pendingFirstRow = next, true
								watchUser.NewProc("SetTimer").Call(window, 3, 25, 0)
								return 0
							}
						}
					}
					if watchTerminalFallbackEligible(result.Problem) {
						outcome := a.activateWatchRowSelected(request.Press, request.ReleaseY, theme, true)
						if outcome == "activation-requested" {
							setNotice(watchActionNotice(result.Problem))
						} else if notice := watchActionNotice(outcome); notice != "" {
							setNotice(notice)
						}
					} else {
						setNotice(watchActionNotice(result.Problem))
					}
					return 0
				}
				if result.TabIndex > 0 {
					a.mu.Lock()
					a.tracker.rememberTerminalTab(request.Press.Row.Sample, result.TabIndex, result.TabCount, result.TabName)
					a.mu.Unlock()
					request.Press.Row.Sample.TerminalTabIndex = result.TabIndex
					request.Press.Row.Sample.TerminalTabCount = result.TabCount
					request.Press.Row.Sample.TerminalTabName = result.TabName
				}
				outcome := a.activateWatchRowSelected(request.Press, request.ReleaseY, theme, true)
				if outcome == "activation-requested" {
					setNotice("")
					if request.Press.Trigger == "first-row-shortcut" {
						go func() {
							s := request.Press.Row.Sample
							focusResult := watchTerminalHelper(terminalContext, s, "terminal-focus")
							if focusResult.Problem != "" {
								a.queueClickRecord(watchClickRecord{Time: time.Now(), PID: s.PID, HWND: s.HWND, Trigger: request.Press.Trigger, Outcome: focusResult.Problem})
							}
						}()
					}
				} else if notice := watchActionNotice(outcome); notice != "" {
					setNotice(notice)
				}
			default:
			}
			return 0
		case 0x312: // WM_HOTKEY: same targets and identity checks as explicit clicks
			if prefs.visible {
				return 0
			}
			if wp == watchParkHotkey || wp == watchRenameHotkey {
				choice, key, problem, trigger := settings.ParkShortcut, "P", parkProblem, "park-shortcut"
				if wp == watchRenameHotkey {
					choice, key, problem, trigger = settings.RenameShortcut, "R", renameProblem, "rename-shortcut"
				}
				if row, ok := foregroundTarget(); ok && !prefs.visible && !pressed.Active && !dragging && problem == "" && watchActionShortcutChoice(choice, key) != "Off" {
					pendingShortcut = watchPanelPress{Active: true, Kind: "row", Row: row, Time: time.Now(), Trigger: trigger, RowIndex: -1}
					pendingFirstRow = false
					watchUser.NewProc("SetTimer").Call(window, 3, 25, 0)
				}
				return 0
			}
			if wp == watchFirstRowHotkey {
				foreground, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
				var activePID uint32
				if row, ok := foregroundTarget(); ok {
					activePID = row.Sample.PID
				}
				if p, ok := attentionCycle.next(painted, currentDesktop, activePID, foreground); ok && firstRowProblem == "" && watchFirstRowChoice(settings.FirstRowShortcut) != "Off" && !pressed.Active && !dragging {
					p.Time = time.Now()
					p.Trigger = "first-row-shortcut"
					a.logClick(p, p.Y, watchReadTarget(p.Row.Sample), "shortcut-received", false, false)
					pendingShortcut, pendingFirstRow = p, true
					firstRowForeground = foreground
					watchUser.NewProc("SetTimer").Call(window, 3, 25, 0)
				} else if !ok {
					a.queueClickRecord(watchClickRecord{Time: time.Now(), Trigger: "first-row-shortcut", Outcome: "shortcut-no-eligible-target", ForegroundAfter: foreground, ForegroundPID: watchWindowPID(foreground)})
				}
				return 0
			}
			if p, ok := watchShortcutRow(painted, wp); ok && shortcutProblem == "" && watchShortcutModifiers(settings.Shortcuts) != 0 && !pressed.Active && !dragging {
				p.Time = time.Now()
				p.Trigger = "numbered-shortcut"
				a.logClick(p, p.Y, watchReadTarget(p.Row.Sample), "shortcut-received", false, false)
				pendingShortcut, pendingFirstRow = p, false
				watchUser.NewProc("SetTimer").Call(window, 3, 25, 0)
			}
			return 0
		case 0x8001: // tray callback: reopening never activates the panel
			if lp == 0x205 {
				switch watchShowTrayMenu(window) {
				case watchMenuExit:
					watchRequestExit(window)
					return 0
				case watchMenuShow:
					// Share the left-click Show action below.
					lp = 0x202
				}
			}
			if lp == 0x202 {
				settings.Hidden = false
				a.persistSettings(settings)
				watchUser.NewProc("ShowWindow").Call(window, 4)
				resize()
			}
			return 0
		case 0x7e: // display configuration changed; disconnected selection falls back
			monitors = watchMonitors()
			resize()
			return 0
		case 0x84: // WM_NCHITTEST: let Windows handle native caption dragging
			pt := watchPoint{int32(int16(lp)), int32(int16(lp >> 16))}
			watchUser.NewProc("ScreenToClient").Call(window, uintptr(unsafe.Pointer(&pt)))
			if watchHeaderDragArea(int(pt.X), int(pt.Y)) {
				return 2 // HTCAPTION
			}
			return 1 // HTCLIENT
		case 0xA1: // WM_NCLBUTTONDOWN: native modal move loop on caption, then restore prior focus
			if wp == 2 {
				return beginNativeDrag(lp)
			}
		case 0xA3, 0xA4, 0xA5: // Never maximize on caption double-click or open a system menu
			return 0
		case 0x112: // WM_SYSCOMMAND: avoid false panel-stall reports during modal move loop
			if wp&0xFFF0 == 0xF010 {
				a.ui.step("idle")
			}
		case 0x231: // WM_ENTERSIZEMOVE
			if !dragging {
				if fg, _, _ := watchUser.NewProc("GetForegroundWindow").Call(); fg != 0 && fg != hwnd {
					prevDragForeground = fg
				}
				var rect watchRect
				watchUser.NewProc("GetWindowRect").Call(hwnd, uintptr(unsafe.Pointer(&rect)))
				dragStart = watchPoint{rect.Left, rect.Top}
				dragging = true
			}
			a.ui.step("idle")
			return 0
		case 0x232: // WM_EXITSIZEMOVE
			finishDrag()
			restoreDragFocus()
			return 0
		case 0x21:
			return 3 // WM_MOUSEACTIVATE: deliver click, never focus panel
		case 0x113: // WM_TIMER
			// TrackPopupMenu pumps this same window's messages. Keep refreshes
			// from moving its owner or changing the row beneath an open menu.
			if popupOpen {
				return 0
			}
			if dragging && wp == 1 {
				return 0
			}
			select {
			case result := <-autostartResults:
				autostart, autostartBusy = result, false
				prefs.refresh()
				watchUser.NewProc("InvalidateRect").Call(window, 0, 1)
			default:
			}
			if wp == 3 {
				if !pendingShortcut.Active {
					return 0
				}
				if !watchShortcutReleased(func(key uintptr) bool {
					state, _, _ := watchUser.NewProc("GetAsyncKeyState").Call(key)
					return state&0x8000 != 0
				}) && time.Since(pendingShortcut.Time) < 3*time.Second {
					return 0
				}
				watchUser.NewProc("KillTimer").Call(window, 3)
				p := pendingShortcut
				pendingShortcut.Active = false
				if time.Since(p.Time) >= 3*time.Second {
					a.logClick(p, p.Y, watchReadTarget(p.Row.Sample), "shortcut-release-timeout", false, false)
					return 0
				}
				a.mu.Lock()
				entry := a.tracker.entries[p.Row.Sample.PID]
				eligible := entry != nil && (!pendingFirstRow || entry.nextSessionEligible(settings.IncludeErrorSessions))
				a.mu.Unlock()
				if eligible && !prefs.visible && !pressed.Active && !dragging {
					if p.Trigger == "park-shortcut" || p.Trigger == "rename-shortcut" {
						active, ok := foregroundTarget()
						if !ok || !watchSameClickSession(active.Sample, p.Row.Sample) || watchTargetProblem(p.Row.Sample, watchReadTarget(p.Row.Sample)) != "" {
							return 0
						}
						if p.Trigger == "park-shortcut" {
							a.mu.Lock()
							if err := a.toggleRowPark(p.Row.Sample); err != nil {
								desktopProblem = err.Error()
							}
							a.save()
							a.mu.Unlock()
						} else if watchCanReviewName(p.Row.Sample) {
							select {
							case nameRequests <- p.Row.Sample:
							default:
							}
						}
						return 0
					}
					// A failed desktop pull must not dead-end the rotation: fall
					// through to the next attention candidate and log each attempt.
					lastOutcome := ""
					for attempt := 0; attempt < len(rows)+1; attempt++ {
						outcome := a.activateWatchRow(p, p.Y, theme)
						lastOutcome = outcome
						if !pendingFirstRow || (outcome != "desktop-move-failed" && outcome != "terminal-tab-not-found" && outcome != "terminal-tab-ambiguous") {
							break
						}
						foreground, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
						var activePID uint32
						if row, ok := foregroundTarget(); ok {
							activePID = row.Sample.PID
						}
						next, ok := attentionCycle.nextAfterFailure(painted, currentDesktop, activePID, foreground)
						if !ok {
							break
						}
						next.Time = time.Now()
						next.Trigger = "first-row-shortcut"
						a.logClick(next, next.Y, watchReadTarget(next.Row.Sample), "shortcut-received", false, false)
						p = next
					}
					if notice := watchActionNotice(lastOutcome); notice != "" {
						setNotice(notice)
					} else if lastOutcome == "activation-requested" {
						setNotice("")
					}
					watchSetLift(window, true)
				} else {
					a.logClick(p, p.Y, watchReadTarget(p.Row.Sample), "shortcut-cancelled", false, false)
				}
				return 0
			}
			liftForeground, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
			a.foregroundLift.update(liftForeground, watchLiftIdentity, watchSetLift)
			if a.foregroundLift.sample.HWND != 0 {
				watchSetLift(window, true) // target stacking may complete asynchronously
			}
			if a.exitRequested.Load() {
				watchUser.NewProc("DestroyWindow").Call(window)
				return 0
			}
			// A nonactivating window may not receive mouse-up outside its
			// visible area. Cancel that abandoned press without activating.
			if pressed.Active && time.Since(pressed.Time) >= time.Second {
				buttons, _, _ := watchUser.NewProc("GetAsyncKeyState").Call(1)
				if buttons&0x8000 == 0 {
					p := pressed
					pressed.Active = false
					watchUser.NewProc("ReleaseCapture").Call()
					if p.Kind == "row" {
						a.logClick(p, -1, watchReadTarget(p.Row.Sample), "release-not-delivered", false, false)
					}
				}
			}
			newDesktop := a.currentDesktop()
			desktops = a.desktopList()
			allRows, flashes, taskbarStates := a.snapshotPanelSignals(newDesktop)
			a.ui.step("timer.layout")
			rows, summaries = watchPanelLayout(allRows, newDesktop, desktops, settings.includedDesktops())
			foreground, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
			rows = watchActiveRows(rows, foreground)
			stoppedCount = 0
			unknownCount = 0
			for _, row := range rows {
				if row.Stopped && !row.Parked {
					stoppedCount++
				}
				if row.Sample.State == "unknown" {
					unknownCount++
				}
			}
			// Hide persists across refreshes. The tray Show action restores the panel.
			currentDesktop = newDesktop
			updateTray := stoppedCount != lastCount
			if updateTray {
				lastCount = stoppedCount
			}
			watchQueueShellUpdate(shellUpdates, watchShellUpdate{
				flashes:      flashes,
				taskbar:      taskbarStates,
				stoppedCount: stoppedCount,
				updateTray:   updateTray,
			})
			if offset >= len(rows) {
				offset = 0
			}
			if actionNotice != "" && !actionNoticeUntil.IsZero() && time.Now().After(actionNoticeUntil) {
				actionNotice = ""
				actionNoticeUntil = time.Time{}
			}
			if !settings.Hidden && !pressed.Active && !dragging {
				frame := newWatchPanelFrame(rows, summaries, offset, capacity, false)
				key := fmt.Sprintf("%d|%d|%v|%d|%s|%v|%s", len(frame.Rows), len(desktops), settings.CompactMode, offset, currentDesktop, summaries, actionNotice)
				a.mu.Lock()
				header := fmt.Sprintf("%d|%d|%s|%s|%s", stoppedCount, unknownCount, a.problemCode, a.shelfProblem, desktopProblem)
				a.mu.Unlock()
				tick := time.Now().Unix() / 10
				if key != lastRender {
					lastRender = key
					resize()
					frame = newWatchPanelFrame(rows, summaries, offset, capacity, false)
					lastRowKeys = nil
				}
				dirty := func(r watchRect) { watchUser.NewProc("InvalidateRect").Call(window, uintptr(unsafe.Pointer(&r)), 0) }
				if header != lastHeader {
					dirty(watchRect{0, 0, 194, 34})
					lastHeader = header
				}
				{
					if len(lastRowKeys) != len(frame.Rows) {
						lastRowKeys = make([]string, len(frame.Rows))
					}
					for i, row := range frame.Rows {
						k := watchPanelRenderKey([]watchEntry{row}, nil, 0, 1, currentDesktop, 0, 0, 0)
						top := int32(34 + i*panelRowHeight(settings.CompactMode))
						if lastRowKeys[i] != k {
							dirty(watchRect{0, top, 360, top + int32(panelRowHeight(settings.CompactMode))})
							lastRowKeys[i] = k
						} else if !settings.CompactMode && tick != lastClock {
							dirty(watchRect{150, top + 2, 224, top + 23})
						}
					}
				}
				lastClock = tick
			}
			return 0
		case 0x20a: // WM_MOUSEWHEEL, scroll a bounded viewport
			if pressed.Active {
				return 0
			}
			if int16(wp>>16) < 0 {
				if offset+capacity < len(rows) {
					offset++
				}
			} else if offset > 0 {
				offset--
			}
			watchUser.NewProc("InvalidateRect").Call(window, 0, 1)
			return 0
		case 0x7b: // WM_CONTEXTMENU: choose the last painted session, never activate it.
			if painted.Menu {
				return 0
			}
			point := watchPoint{int32(int16(lp & 0xffff)), int32(int16((lp >> 16) & 0xffff))}
			client := point
			watchUser.NewProc("ScreenToClient").Call(window, uintptr(unsafe.Pointer(&client)))
			p := painted.hit(int(client.X), int(client.Y))
			if p.Kind != "row" {
				return 0
			}
			row := p.Row
			if watchTargetProblem(row.Sample, watchReadTarget(row.Sample)) != "" {
				return 0
			}
			popupOpen = true
			choice := watchShowRowMenu(window, row, point)
			popupOpen = false
			if watchTargetProblem(row.Sample, watchReadTarget(row.Sample)) != "" {
				return 0
			}
			switch choice {
			case watchRowPin, watchRowParkDesktop:
				a.mu.Lock()
				e := a.tracker.entries[row.Sample.PID]
				if e != nil && watchSameClickSession(e.Sample, row.Sample) && !e.Parked && !e.Pinned {
					if choice == watchRowPin {
						e.Pinned = true
					} else if err := a.parkDesktop(e); err != nil {
						desktopProblem = err.Error()
					}
					a.save()
				}
				a.mu.Unlock()
			case watchRowRename:
				select {
				case nameRequests <- row.Sample:
				default:
				}
			case watchRowShelve:
				select {
				case shelfRequests <- struct{ action, input string }{"review", shelfReviewJSON(row.Sample)}:
				default:
				}
			case watchRowCancelShelve:
				select {
				case shelfRequests <- struct{ action, input string }{"cancel-source", shelfReviewJSON(row.Sample)}:
				default:
				}
			}
			return 0
		case 0x201: // WM_LBUTTONDOWN: select the last fully painted target
			pressed = painted.hit(int(int16(lp)), int(int16(lp>>16)))
			if pressed.Active {
				pressed.Time = time.Now()
				pressed.Screen = watchPoint{int32(pressed.X), int32(pressed.Y)}
				watchUser.NewProc("ClientToScreen").Call(window, uintptr(unsafe.Pointer(&pressed.Screen)))
				watchUser.NewProc("SetCapture").Call(window)
			}
			return 0
		case 0x200: // WM_MOUSEMOVE: promote header button drags into native window move
			if pressed.Active && pressed.Kind == "header" && wp&1 != 0 && primaryMouseDown() {
				var cursor watchPoint
				if ok, _, _ := watchUser.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&cursor))); ok != 0 {
					dx, dy := cursor.X-pressed.Screen.X, cursor.Y-pressed.Screen.Y
					if dx > 8 || dx < -8 || dy > 8 || dy < -8 {
						pressed.Active = false
						watchUser.NewProc("ReleaseCapture").Call()
						if primaryMouseDown() {
							screenLP := (uintptr(uint16(cursor.Y)) << 16) | uintptr(uint16(cursor.X))
							beginNativeDrag(screenLP)
						}
					}
				}
			}
			return 0
		case 0x215, 0x1f: // capture lost / cancel mode: never activate
			if pressed.Active {
				p := pressed
				pressed.Active = false
				watchUser.NewProc("ReleaseCapture").Call()
				if p.Kind == "row" {
					a.logClick(p, -1, watchReadTarget(p.Row.Sample), "cancelled", false, false)
				}
				resize()
			}
			return 0
		case 0x202: // WM_LBUTTONUP: use the saved press, never re-hit-test
			p := pressed
			pressed.Active = false
			watchUser.NewProc("ReleaseCapture").Call()
			if !p.Active {
				// Diagnose a missed down event without ever using release to
				// choose an activation target.
				rx, ry := int(int16(lp)), int(int16(lp>>16))
				candidate := painted.hit(rx, ry)
				if candidate.Kind == "row" {
					candidate.Screen = watchPoint{int32(candidate.X), int32(candidate.Y)}
					watchUser.NewProc("ClientToScreen").Call(window, uintptr(unsafe.Pointer(&candidate.Screen)))
					a.logClick(candidate, candidate.Y, watchReadTarget(candidate.Row.Sample), "release-without-press", false, false)
					setNotice(watchActionNotice("release-without-press"))
				} else if ry >= 34 {
					a.queueClickRecord(watchClickRecord{Time: time.Now(), Y: ry, ReleaseY: ry, RowIndex: -1, Outcome: "panel-miss", PaintGeneration: painted.Generation, PaintedPanelTop: painted.PanelTop})
				}
				return 0
			}
			defer resize()
			releaseY := int(int16(lp >> 16))
			point := watchPoint{int32(int16(lp)), int32(releaseY)}
			watchUser.NewProc("ClientToScreen").Call(window, uintptr(unsafe.Pointer(&point)))
			dx, dy := point.X-p.Screen.X, point.Y-p.Screen.Y
			if dx > 8 || dx < -8 || dy > 8 || dy < -8 {
				if p.Kind == "row" {
					a.logClick(p, releaseY, watchReadTarget(p.Row.Sample), "drag-cancelled", false, false)
				}
				return 0
			}
			x, y := p.X, p.Y
			if y < 34 {
				if x >= 316 {
					settings.Hidden = true
					a.persistSettings(settings)
					watchUser.NewProc("ShowWindow").Call(window, 0)
					return 0
				}
				if x >= 96 && x < 168 {
					if !popupOpen {
						popupOpen = true
						watchShowRecents(window, a.dir)
						popupOpen = false
					}
					return 0
				}
				if x >= 168 && x < 245 {
					select {
					case shelfRequests <- struct{ action, input string }{"ui", ""}:
					default:
					}
					return 0
				}
				if x >= 245 {
					if !autostartBusy {
						autostartBusy = true
						go func() { autostartResults <- watchAutostartQuery(a.dir, "status") }()
					}
					theme = loadWatchTheme(a.dir)
					monitors = watchMonitors()
					desktops = a.desktopList()
					prefs.open(window, preferenceRows)
				}
				resize()
				return 0
			}
			// Desktop summaries only change the panel view. Never fall through
			// to the session activation path, including for non-toggle summaries.
			if p.Kind == "summary" {
				if summary := p.Summary; summary.Toggle {
					if x >= 36 {
						goDesktop(summary.DesktopID, p, releaseY)
						return 0
					}
					a.mu.Lock()
					settings.toggleDesktop(summary.DesktopID)
					a.persistSettings(settings)
					rows, summaries = watchPanelLayout(a.tracker.panelRows(), currentDesktop, desktops, settings.includedDesktops())
					a.save()
					a.mu.Unlock()
					offset = 0
					resize()
				} else {
					a.queueClickRecord(watchClickRecord{Time: time.Now(), PressTime: p.Time, Y: p.Y, ReleaseY: releaseY, ScreenY: p.Screen.Y, RowIndex: -1, Label: p.Summary.Text, Outcome: "summary-not-selectable", PaintGeneration: p.Generation, PaintedPanelTop: p.PanelTop})
					setNotice(watchActionNotice("summary-not-selectable"))
				}
				return 0
			}
			if p.Kind != "row" {
				return 0
			}
			row := p.Row
			state := watchReadTarget(row.Sample)
			problem := watchTargetProblem(row.Sample, state)
			a.mu.Lock()
			current := a.tracker.entries[row.Sample.PID]
			if problem == "" && (current == nil || !watchSameClickSession(row.Sample, current.Sample)) {
				problem = "session-identity-changed"
			}
			a.mu.Unlock()
			if problem != "" {
				a.logClick(p, releaseY, state, problem, false, false)
				setNotice(watchActionNotice(problem))
				return 0
			}
			parkTop := 34
			if painted.Compact {
				parkTop = 19
			}
			if x >= 330 || row.Pinned && x >= 322 && (y-34)%panelRowHeight(painted.Compact) >= parkTop {
				if (y-34)%panelRowHeight(painted.Compact) >= parkTop {
					a.mu.Lock()
					if row.Pinned {
						if e := a.tracker.entries[row.Sample.PID]; e != nil && watchSameClickSession(e.Sample, row.Sample) {
							e.Pinned = false
						}
					} else if err := a.toggleRowPark(row.Sample); err != nil {
						desktopProblem = err.Error()
					}
					a.save()
					rows, summaries = watchPanelLayout(a.tracker.panelRows(), currentDesktop, desktops, settings.includedDesktops())
					a.mu.Unlock()
					a.logClick(p, releaseY, state, "park-toggled", false, false)
					return 0
				}
				// Let normal exit detection remove the row and record the closed session.
				if err := watchCloseSession(row.Sample); err != nil {
					desktopProblem = fmt.Sprintf("Could not close window: %v", err)
					a.logClick(p, releaseY, state, "close-failed", false, false)
					return 0
				}
				a.logClick(p, releaseY, state, "close-requested", false, false)
				return 0
			}
			doubleTime, _, _ := watchUser.NewProc("GetDoubleClickTime").Call()
			doubleWidth, _, _ := watchUser.NewProc("GetSystemMetrics").Call(36)
			doubleHeight, _, _ := watchUser.NewProc("GetSystemMetrics").Call(37)
			if watchDoubleSelection(previousSelection, p, time.Duration(doubleTime)*time.Millisecond, int32(doubleWidth), int32(doubleHeight)) {
				p.Trigger = "double-click"
				previousSelection = watchPanelPress{}
			} else {
				previousSelection = p
			}
			// A row click on another desktop pulls that window onto the
			// current desktop during activation; the owner's desktop never
			// switches. Desktop summaries keep the explicit go-to action.
			outcome := a.activateWatchRow(p, releaseY, theme)
			if notice := watchActionNotice(outcome); notice != "" {
				setNotice(notice)
			} else if outcome == "activation-requested" {
				setNotice("")
			}
			watchSetLift(window, true)
			return 0
		case 0x14: // WM_ERASEBKGND: the paint buffer supplies the background.
			return 1
		case 0x0f: // WM_PAINT
			var ps watchPaint
			dc, _, _ := watchUser.NewProc("BeginPaint").Call(window, uintptr(unsafe.Pointer(&ps)))
			paintDC := dc
			var buffer, bufferDC uintptr
			if bufferInit == 0 && ps.Rect.Right > ps.Rect.Left && ps.Rect.Bottom > ps.Rect.Top {
				buffer, _, _ = panelThemeDLL.NewProc("BeginBufferedPaint").Call(dc, uintptr(unsafe.Pointer(&ps.Rect)), 0, 0, uintptr(unsafe.Pointer(&bufferDC)))
				if buffer != 0 {
					dc = bufferDC
				}
			}
			watchUser.NewProc("FillRect").Call(dc, uintptr(unsafe.Pointer(&ps.Rect)), brush)
			frame := painted
			if !pressed.Active && !popupOpen {
				frame = newWatchPanelFrame(rows, summaries, offset, capacity, false)
				frame.Compact = settings.CompactMode
				for i := range frame.Rows {
					if !settings.SuggestSessionNames || frame.Rows[i].Parked {
						frame.Rows[i].Sample.SuggestedName = ""
					}
				}
				frame.Generation = painted.Generation + 1
				var rect watchRect
				watchUser.NewProc("GetWindowRect").Call(window, uintptr(unsafe.Pointer(&rect)))
				frame.PanelTop = rect.Top
			}
			watchGDI.NewProc("SetBkMode").Call(dc, 1)
			watchGDI.NewProc("SetTextColor").Call(dc, 0xf2f0ed)
			font, _, _ := watchGDI.NewProc("GetStockObject").Call(17)
			old, _, _ := watchGDI.NewProc("SelectObject").Call(dc, font)
			header := "Agents"
			if unknownCount > 0 {
				header = fmt.Sprintf("%d unknown", unknownCount)
			}
			a.mu.Lock()
			problem := a.problem
			problemCode := a.problemCode
			shelfProblem := a.shelfProblem
			problemStage := ""
			if a.lastReaderError != nil {
				problemStage = a.lastReaderError.Stage
			}
			a.mu.Unlock()
			if problem != "" {
				header = watchReaderHeader(problemCode, problemStage)
				watchGDI.NewProc("SetTextColor").Call(dc, theme.rowColour("error"))
			}
			if shelfProblem != "" {
				header = shelfProblem
			}
			if desktopProblem != "" {
				header = desktopProblem
			}
			watchText(dc, header, 12, 8, 94, 30)
			watchText(dc, "Recents", 100, 8, 166, 30)
			watchText(dc, "Shelf", 170, 8, 211, 30)
			watchShelfBadge(dc, a.shelfCount.Load())
			watchGDI.NewProc("SetTextColor").Call(dc, 0xf2f0ed)
			watchText(dc, "Settings", 249, 8, 312, 30)
			watchText(dc, "Hide", 324, 8, 358, 30)
			{
				for i, row := range frame.Rows {
					top := int32(34 + i*panelRowHeight(frame.Compact))
					bounds := watchRect{0, top, 360, top + int32(panelRowHeight(frame.Compact))}
					if bounds.Bottom <= ps.Rect.Top || bounds.Top >= ps.Rect.Bottom {
						continue
					}
					// BeginPaint's DC retains the precise update region even when the
					// buffered DC spans several disjoint invalidated rows.
					visible, _, _ := watchGDI.NewProc("RectVisible").Call(paintDC, uintptr(unsafe.Pointer(&bounds)))
					if visible == 0 {
						continue
					}
					age := time.Since(row.Changed)
					phase := row.Sample.Phase
					if phase == "" {
						phase = "idle"
						if row.Sample.State == "busy" {
							phase = "working"
						}
						if row.Sample.State == "prompt" {
							phase = "waiting"
						}
					}
					status := firstNonEmpty(row.Sample.Reason, phase)
					if row.Parked {
						phase = "parked"
					}
					if phase == "working" {
						status = "RUNNING"
					}
					colour := theme.rowColour(phase)
					metadata := theme.colour(theme.Metadata)
					if prominent := watchProminentStatus(phase); prominent != "" {
						watchFill(dc, watchRect{0, top, 360, top + int32(panelRowHeight(frame.Compact)) - 1}, theme.rowColour(phase))
						colour, metadata = theme.colour("#191919"), theme.colour("#493713")
						if row.Parked {
							colour, metadata = theme.colour("#D4D9DE"), theme.colour("#B2B8BF")
						}
						status = prominent
						if inputFont != 0 && phase != "parked" && phase != "idle" && phase != "question" && phase != "review" {
							watchGDI.NewProc("SelectObject").Call(dc, inputFont)
						}
					}
					watchGDI.NewProc("SetTextColor").Call(dc, colour)
					if !frame.Compact {
						watchText(dc, status, 12, top+2, 145, top+22)
						watchGDI.NewProc("SelectObject").Call(dc, font)
						watchText(dc, age.Round(time.Second).String(), 150, top+3, 224, top+22)
						watchText(dc, row.Sample.Context, 230, top+3, 328, top+22)
					}
					watchGDI.NewProc("SelectObject").Call(dc, font)
					watchGDI.NewProc("SetTextColor").Call(dc, colour)
					descriptionTop := top + 22
					if phase == "parked" || phase == "idle" || phase == "question" || phase == "review" || phase == "working" {
						descriptionTop = top + 16
					}
					if frame.Compact {
						descriptionTop = top + 1
					}
					if inputFont != 0 {
						watchGDI.NewProc("SelectObject").Call(dc, inputFont)
					}
					watchText(dc, watchRowDescription(row.Sample), 12, descriptionTop, 328, descriptionTop+18)
					watchGDI.NewProc("SelectObject").Call(dc, font)
					watchGDI.NewProc("SetTextColor").Call(dc, metadata)
					meta := firstNonEmpty(row.Sample.Desktop, "Desktop ?")
					if pending := a.shelfPending.Load(); pending != nil && (*pending)[watchNameKey(row.Sample)] {
						meta = "shelving pending"
					}
					if !watchDesktopSelectable(row.Sample.DesktopID, currentDesktop) {
						if settings.DisableForeground {
							meta += " (view only)"
						} else {
							meta += " (go to)"
						}
					}
					metadataTop := top + int32(panelRowHeight(frame.Compact)) - 16
					watchText(dc, meta+" | "+watchRowActivity(row.Sample), 12, metadataTop, 270, metadataTop+17)
					watchText(dc, row.Sample.displayTool(), 276, metadataTop, 328, metadataTop+17)
					if !frame.Compact && shortcutProblem == "" && watchShortcutModifiers(settings.Shortcuts) != 0 {
						watchText(dc, watchShortcutDigit(i), 337, top+2, 358, top+20)
					}
					closeTop := top + 18
					if frame.Compact {
						closeTop = top
					}
					watchText(dc, "x", 336, closeTop, 358, closeTop+18)
					parkLabel := "park"
					parkLeft := int32(330)
					if row.Pinned {
						parkLabel = "unpin"
						parkLeft = 322
					} else if row.Parked {
						parkLabel = "^"
						parkLeft = 336
					}
					watchText(dc, parkLabel, parkLeft, metadataTop, 360, metadataTop+17)
					watchGDI.NewProc("SetTextColor").Call(dc, 0xf2f0ed)
				}
				for i, summary := range frame.Summaries {
					top := int32(34 + len(frame.Rows)*panelRowHeight(frame.Compact) + i*28)
					watchGDI.NewProc("SetTextColor").Call(dc, theme.colour(theme.Metadata))
					watchText(dc, summary.Text, 12, top+4, 350, top+26)
				}
				if actionNotice != "" {
					top := int32(34 + len(frame.Rows)*panelRowHeight(frame.Compact) + len(frame.Summaries)*28)
					watchFill(dc, watchRect{0, top, 360, top + watchNoticeHeight}, theme.colour("#2d2417"))
					watchGDI.NewProc("SetTextColor").Call(dc, theme.rowColour("error"))
					watchText(dc, actionNotice, 12, top+4, 348, top+watchNoticeHeight-2)
				}
			}
			watchGDI.NewProc("SelectObject").Call(dc, old)
			if buffer != 0 {
				panelThemeDLL.NewProc("EndBufferedPaint").Call(buffer, 1)
			}
			watchUser.NewProc("EndPaint").Call(window, uintptr(unsafe.Pointer(&ps)))
			if dc != 0 {
				frame.IncludeErrors = settings.IncludeErrorSessions
				painted = frame
			}
			return 0
		case 2:
			go watchRuntimeEvent(a.dir, "window-destroyed", "", 0)
			watchUser.NewProc("PostQuitMessage").Call(0)
			return 0
		}
		r, _, _ := watchUser.NewProc("DefWindowProcW").Call(window, uintptr(msg), wp, lp)
		return r
	})
	arrow, _, _ := watchUser.NewProc("LoadCursorW").Call(0, 32512)
	class := watchClass{Proc: proc, Instance: uintptr(instance), Cursor: arrow, Background: brush, Name: name}
	class.Size = uint32(unsafe.Sizeof(class))
	if r, _, err := watchUser.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&class))); r == 0 {
		return fmt.Errorf("register panel: %v", err)
	}
	defer watchUser.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(name)), uintptr(instance))
	// WS_EX_NOACTIVATE | WS_EX_TOOLWINDOW | WS_EX_TOPMOST; WS_POPUP.
	window, _, err := watchUser.NewProc("CreateWindowExW").Call(0x08000088, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), 0x80000000, 0, 0, 360, 34, 0, 0, uintptr(instance), 0)
	if window == 0 {
		return fmt.Errorf("create panel: %v", err)
	}
	hwnd = window
	a.selectTerminal = func(request watchTerminalRequest) {
		select {
		case terminalRequests <- request:
		default:
			// One helper at a time, with only the newest request queued.
			select {
			case <-terminalRequests:
			default:
			}
			terminalRequests <- request
		}
	}
	go func() {
		for {
			select {
			case <-terminalContext.Done():
				return
			case request := <-terminalRequests:
				helper := watchTerminalHelper(terminalContext, request.Press.Row.Sample, "terminal-select")
				result := watchTerminalResult{Request: request, Problem: helper.Problem, TabIndex: helper.TabIndex, TabCount: helper.TabCount, TabName: helper.TabName}
				select {
				case terminalResults <- result:
					watchUser.NewProc("PostMessageW").Call(window, 0x8002, 0, 0)
				case <-terminalContext.Done():
					return
				}
			}
		}
	}()
	applyShortcuts()
	applyFirstRowShortcut()
	applyParkShortcut()
	applyRenameShortcut()
	defer func() {
		unregisterShortcut(watchParkHotkey)
		unregisterShortcut(watchRenameHotkey)
		unregisterShortcut(watchFirstRowHotkey)
		for i := 0; i < 10; i++ {
			unregisterShortcut(watchHotkeyBase + uintptr(i))
		}
	}()
	icon, _, _ := watchUser.NewProc("LoadIconW").Call(uintptr(instance), 1)
	if icon == 0 {
		icon, _, _ = watchUser.NewProc("LoadIconW").Call(0, 32512)
	}
	tray = watchTrayData{HWND: hwnd, ID: 1, Callback: 0x8001, Icon: icon}
	// Explorer owns the tray. The panel works without it, so a hung or missing
	// Explorer must not stop the watcher; the shell worker adds the icon.
	shellCtx, cancelShell := context.WithCancel(context.Background())
	shellDone := make(chan struct{})
	go func() {
		defer close(shellDone)
		runWatchShellWorker(shellCtx, shellUpdates, tray)
	}()
	defer func() {
		cancelShell()
		select {
		case <-shellDone:
		case <-time.After(500 * time.Millisecond):
		}
	}()
	resize()
	watchUser.NewProc("SetTimer").Call(hwnd, 1, 1000, 0)
	var msg watchMessage
	a.ui.step("idle")
	for {
		r, _, err := watchUser.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) == -1 {
			return fmt.Errorf("panel message loop: %v", err)
		}
		if r == 0 {
			break
		}
		if prefs.handlesMessage(&msg) {
			continue
		}
		watchUser.NewProc("TranslateMessage").Call(uintptr(unsafe.Pointer(&msg)))
		watchUser.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(&msg)))
	}
	return nil
}

func watchText(dc uintptr, text string, left, top, right, bottom int32) {
	r := watchRect{left, top, right, bottom}
	u := windows.StringToUTF16(text)
	watchUser.NewProc("DrawTextW").Call(dc, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(&r)), 0x20|0x8000|0x100) // single line, ellipsis, no & mnemonics
}

func watchShelfBadge(dc uintptr, count int64) {
	label := windows.StringToUTF16(fmt.Sprint(count))
	const diameter = 20
	width := diameter + 6*(len(label)-2)
	rect := watchRect{198, 5, 198 + int32(width), 5 + diameter}
	// Half-coverage white over red gives the one-pixel ring hairline weight.
	for inset, colour := range []uintptr{0x3333bc, 0x9999de, 0x3333bc} {
		i := uintptr(inset)
		brush, _, _ := watchGDI.NewProc("CreateSolidBrush").Call(colour)
		region, _, _ := watchGDI.NewProc("CreateRoundRectRgn").Call(uintptr(rect.Left)+i, uintptr(rect.Top)+i, uintptr(rect.Right)-i+1, uintptr(rect.Bottom)-i+1, diameter-2*i, diameter-2*i)
		watchGDI.NewProc("FillRgn").Call(dc, region, brush)
		watchGDI.NewProc("DeleteObject").Call(region)
		watchGDI.NewProc("DeleteObject").Call(brush)
	}
	old, _, _ := watchGDI.NewProc("SetTextColor").Call(dc, 0xffffff)
	watchUser.NewProc("DrawTextW").Call(dc, uintptr(unsafe.Pointer(&label[0])), uintptr(len(label)-1), uintptr(unsafe.Pointer(&rect)), 0x25) // centered horizontally and vertically, single line
	watchGDI.NewProc("SetTextColor").Call(dc, old)
}

func watchFill(dc uintptr, rect watchRect, colour uintptr) {
	brush, _, _ := watchGDI.NewProc("CreateSolidBrush").Call(colour)
	watchUser.NewProc("FillRect").Call(dc, uintptr(unsafe.Pointer(&rect)), brush)
	watchGDI.NewProc("DeleteObject").Call(brush)
}
