//go:build windows

package main

import (
	"context"
	"encoding/json"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type watchTerminalHelperResult struct {
	Problem  string `json:"problem,omitempty"`
	TabIndex int    `json:"tab_index,omitempty"`
	TabCount int    `json:"tab_count,omitempty"`
	TabName  string `json:"tab_name,omitempty"`
}

// UI Automation can block in another application's provider. Isolate it from
// both the panel thread and the sequential status reader, on explicit selection
// only. The helper never types keys, changes titles or launches a Terminal.
func watchTerminalHelper(parent context.Context, s watchSample, action string) watchTerminalHelperResult {
	exe, err := os.Executable()
	if err != nil {
		return watchTerminalHelperResult{Problem: "terminal-helper-unavailable"}
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	input, _ := json.Marshal(s)
	cmd := helperCommand(ctx, exe, string(input), action, strconv.FormatUint(uint64(s.PID), 10))
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return watchTerminalHelperResult{Problem: "terminal-tab-timeout"}
	}
	var result watchTerminalHelperResult
	if err != nil || json.Unmarshal(out, &result) != nil {
		return watchTerminalHelperResult{Problem: "terminal-helper-failed"}
	}
	return result
}

type watchTerminalRequest struct {
	Press      watchPanelPress
	ReleaseY   int
	Generation uint64
}

type watchTerminalResult struct {
	Request  watchTerminalRequest
	Problem  string
	TabIndex int
	TabCount int
	TabName  string
}

// Titles are not global identities. Only an exact, unique match inside the
// console's verified owner is eligible for strict title verification.
func watchTerminalTabIndex(title string, names []string) (int, string) {
	if strings.TrimSpace(title) == "" {
		return -1, "terminal-tab-title-empty"
	}
	index := -1
	for i, name := range names {
		if name != title {
			continue
		}
		if index >= 0 {
			return -1, "terminal-tab-ambiguous"
		}
		index = i
	}
	if index < 0 {
		return -1, "terminal-tab-not-found"
	}
	return index, ""
}

// watchTerminalSelectTabIndex resolves a console's tab inside its verified
// Windows Terminal owner. Exact console-title matches come first, followed by
// saved/sample names, comparable titles (ignoring leading status/spinner
// markers), the sole tab of a single-tab owner, and a previously confirmed
// 1-based tab index.
func watchTerminalSelectTabIndex(consoleTitle string, s watchSample, names []string) (int, string) {
	if len(names) == 0 {
		return -1, "terminal-tab-not-found"
	}
	var candidates []string
	seen := map[string]bool{}
	add := func(v string) {
		if strings.TrimSpace(v) != "" && !seen[v] {
			seen[v] = true
			candidates = append(candidates, v)
		}
	}
	add(consoleTitle)
	add(s.Title)
	add(s.Name)
	add(s.FullName)
	add(s.Task)
	add(s.TerminalTabName)

	ambiguous := false
	ambiguousIndices := map[int]bool{}
	for _, cand := range candidates {
		idx, problem := watchTerminalTabIndex(cand, names)
		if problem == "" {
			return idx, ""
		}
		if problem == "terminal-tab-ambiguous" {
			ambiguous = true
			for i, name := range names {
				if name == cand {
					ambiguousIndices[i] = true
				}
			}
		}
	}
	for _, cand := range candidates {
		want := watchComparableTitle(cand)
		if want == "" {
			continue
		}
		var matches []int
		for i, name := range names {
			if strings.EqualFold(watchComparableTitle(name), want) {
				matches = append(matches, i)
			}
		}
		if len(matches) == 1 {
			return matches[0], ""
		}
		if len(matches) > 1 {
			ambiguous = true
			for _, i := range matches {
				ambiguousIndices[i] = true
			}
		}
	}
	if len(names) == 1 {
		return 0, ""
	}
	indexSafe := s.TerminalTabIndex >= 1 && s.TerminalTabIndex <= len(names) && (s.TerminalTabCount == 0 || len(names) == s.TerminalTabCount)
	if ambiguous {
		if indexSafe && ambiguousIndices[s.TerminalTabIndex-1] {
			return s.TerminalTabIndex - 1, ""
		}
		return -1, "terminal-tab-ambiguous"
	}
	if indexSafe {
		return s.TerminalTabIndex - 1, ""
	}
	return -1, "terminal-tab-not-found"
}

// watchTerminalFallbackEligible reports whether a Terminal tab-lookup failure
// still leaves the verified Terminal window HWND safe to bring to the front.
func watchTerminalFallbackEligible(problem string) bool {
	switch problem {
	case "terminal-tab-not-found",
		"terminal-tab-ambiguous",
		"terminal-tab-timeout",
		"terminal-tab-title-empty",
		"terminal-tab-count-unavailable",
		"terminal-tab-not-selectable",
		"terminal-accessibility-unavailable",
		"terminal-accessibility-architecture",
		"terminal-helper-unavailable",
		"terminal-helper-failed":
		return true
	}
	return false
}

func watchTerminalConsoleTitle() string {
	var title [2048]uint16
	n, _, _ := pGetConsoleTitleW.Call(uintptr(unsafe.Pointer(&title[0])), uintptr(len(title)))
	if n == 0 || n >= uintptr(len(title)-1) {
		return ""
	}
	return windows.UTF16ToString(title[:n])
}

func watchTerminalOwnerValid(s watchSample) bool {
	return watchTerminalOwnerMatches(s, false)
}

func watchTerminalOwnerMatches(s watchSample, allowCloaked bool) bool {
	hwnd, _, _ := k32.NewProc("GetConsoleWindow").Call()
	return watchTerminalOwnerMatchesConsole(s, hwnd, allowCloaked)
}

func watchTerminalOwnerMatchesConsole(s watchSample, consoleHWND uintptr, allowCloaked bool) bool {
	if consoleHWND == 0 {
		return false
	}
	var cloaked uint32
	hr, _, _ := watchDWM.NewProc("DwmGetWindowAttribute").Call(s.HWND, 14, uintptr(unsafe.Pointer(&cloaked)), 4)
	return int32(hr) >= 0 && (allowCloaked || cloaked == 0) && watchWindowClass(s.HWND) == "CASCADIA_HOSTING_WINDOW_CLASS" &&
		watchTargetProblem(s, watchReadTarget(s)) == "" && watchConsolePresentation(consoleHWND) == s.HWND
}

// The vtable slots below follow the Windows SDK UIAutomationClient.h. Using
// native UIA keeps the shipped exe independent of PowerShell or extra packages.
type watchUIAObject struct{ table *[85]uintptr }

func (o *watchUIAObject) call(slot int, args ...uintptr) bool {
	args = append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)
	hr, _, _ := syscall.SyscallN(o.table[slot], args...)
	return int32(hr) >= 0
}

func (o *watchUIAObject) release() { o.call(2) }

func (o *watchUIAObject) stringProperty(slot int) (string, bool) {
	var bstr *uint16
	if !o.call(slot, uintptr(unsafe.Pointer(&bstr))) {
		return "", false
	}
	if bstr == nil {
		return "", true
	}
	defer windows.NewLazySystemDLL("oleaut32.dll").NewProc("SysFreeString").Call(uintptr(unsafe.Pointer(bstr)))
	return windows.UTF16PtrToString(bstr), true
}

func watchDoTerminalTab(s watchSample, verifyOnly bool) string {
	if verifyOnly {
		return watchTerminalAction(s, "terminal-title").Problem
	}
	return watchTerminalAction(s, "terminal-select").Problem
}

func watchTerminalAction(s watchSample, action string) watchTerminalHelperResult {
	verifyOnly := action == "terminal-title"
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	attached := attach(s.PID) == nil
	var consoleHWND uintptr
	if attached {
		consoleHWND, _, _ = k32.NewProc("GetConsoleWindow").Call()
	} else if !verifyOnly && s.ConsoleHWND != 0 {
		// AttachConsole can fail temporarily (WR108) while the console HWND
		// and its verified Terminal owner are still alive. Fall back to the
		// known console HWND ownership chain without guessing by process name.
		consoleHWND = s.ConsoleHWND
	}
	if !watchTerminalOwnerMatchesConsole(s, consoleHWND, verifyOnly) {
		return watchTerminalHelperResult{Problem: "terminal-console-changed"}
	}
	title := ""
	if attached {
		title = watchTerminalConsoleTitle()
	}
	if verifyOnly {
		title = s.Title
	}
	ole := windows.NewLazySystemDLL("ole32.dll")
	hr, _, _ := ole.NewProc("CoInitializeEx").Call(0, 0) // MTA, separate helper
	if int32(hr) < 0 {
		return watchTerminalHelperResult{Problem: "terminal-accessibility-unavailable"}
	}
	defer ole.NewProc("CoUninitialize").Call()
	clsid, _ := windows.GUIDFromString("{FF48DBA4-60EF-4201-AA87-54103EEF594E}")
	iid, _ := windows.GUIDFromString("{30CBE57D-D9D0-452A-AB13-7AC5AC4825EE}")
	var automation *watchUIAObject
	hr, _, _ = ole.NewProc("CoCreateInstance").Call(uintptr(unsafe.Pointer(&clsid)), 0, 1, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&automation)))
	if int32(hr) < 0 || automation == nil {
		return watchTerminalHelperResult{Problem: "terminal-accessibility-unavailable"}
	}
	defer automation.release()
	var window, condition, tabs *watchUIAObject
	if !automation.call(6, s.HWND, uintptr(unsafe.Pointer(&window))) || window == nil {
		return watchTerminalHelperResult{Problem: "terminal-accessibility-unavailable"}
	}
	defer window.release()
	// VARIANT(VT_I4, UIA_TabItemControlTypeId). Windows x64/ARM64 pass this
	// 24-byte value by address. Fail closed on x86 rather than use its ABI.
	if unsafe.Sizeof(uintptr(0)) != 8 {
		return watchTerminalHelperResult{Problem: "terminal-accessibility-architecture"}
	}
	variant := struct {
		vt      uint16
		padding [3]uint16
		value   [2]uintptr
	}{vt: 3, value: [2]uintptr{50019, 0}}
	if !automation.call(23, 30003, uintptr(unsafe.Pointer(&variant)), uintptr(unsafe.Pointer(&condition))) || condition == nil {
		return watchTerminalHelperResult{Problem: "terminal-accessibility-unavailable"}
	}
	defer condition.release()
	if !window.call(6, 4, uintptr(unsafe.Pointer(condition)), uintptr(unsafe.Pointer(&tabs))) || tabs == nil { // descendants
		return watchTerminalHelperResult{Problem: "terminal-accessibility-unavailable"}
	}
	defer tabs.release()
	var count int32
	if !tabs.call(3, uintptr(unsafe.Pointer(&count))) || count < 1 || count > 128 {
		return watchTerminalHelperResult{Problem: "terminal-tab-count-unavailable"}
	}
	names := make([]string, count)
	elements := make([]*watchUIAObject, 0, count)
	defer func() {
		for _, element := range elements {
			element.release()
		}
	}()
	for i := range names {
		var element *watchUIAObject
		if !tabs.call(4, uintptr(i), uintptr(unsafe.Pointer(&element))) || element == nil {
			return watchTerminalHelperResult{Problem: "terminal-tab-changed"}
		}
		elements = append(elements, element)
		var ok bool
		if names[i], ok = element.stringProperty(23); !ok {
			return watchTerminalHelperResult{Problem: "terminal-tab-changed"}
		}
	}
	var index int
	var problem string
	if verifyOnly {
		index, problem = watchTerminalTabIndex(title, names)
	} else {
		index, problem = watchTerminalSelectTabIndex(title, s, names)
	}
	if problem != "" {
		return watchTerminalHelperResult{Problem: problem}
	}
	matchedName := names[index]
	if verifyOnly {
		return watchTerminalHelperResult{TabIndex: index + 1, TabCount: len(names), TabName: matchedName}
	}
	element := elements[index]
	patternIID, _ := windows.GUIDFromString("{A8EFA66A-0FDA-421A-9194-38021F3578EA}")
	var pattern *watchUIAObject
	if !element.call(14, 10010, uintptr(unsafe.Pointer(&patternIID)), uintptr(unsafe.Pointer(&pattern))) || pattern == nil {
		return watchTerminalHelperResult{Problem: "terminal-tab-not-selectable"}
	}
	defer pattern.release()
	name, ok := element.stringProperty(23)
	if !ok || name != matchedName || !watchTerminalOwnerMatchesConsole(s, consoleHWND, false) {
		return watchTerminalHelperResult{Problem: "terminal-tab-changed"}
	}
	if action != "terminal-focus" && !pattern.call(3) { // IUIAutomationSelectionItemPattern.Select
		return watchTerminalHelperResult{Problem: "terminal-tab-selection-failed"}
	}
	var selected int32
	if !pattern.call(6, uintptr(unsafe.Pointer(&selected))) || selected == 0 || !watchTerminalOwnerMatchesConsole(s, consoleHWND, false) {
		return watchTerminalHelperResult{Problem: "terminal-tab-selection-unconfirmed"}
	}
	if action == "terminal-focus" {
		// Windows Terminal exposes each pane as Text with class TermControl
		// and the pane's title as HelpText, including in split tabs.
		variant.value[0] = 50020 // UIA_TextControlTypeId
		var textCondition, items *watchUIAObject
		if !automation.call(23, 30003, uintptr(unsafe.Pointer(&variant)), uintptr(unsafe.Pointer(&textCondition))) || textCondition == nil {
			return watchTerminalHelperResult{Problem: "terminal-input-unavailable"}
		}
		defer textCondition.release()
		if !window.call(6, 4, uintptr(unsafe.Pointer(textCondition)), uintptr(unsafe.Pointer(&items))) || items == nil {
			return watchTerminalHelperResult{Problem: "terminal-input-unavailable"}
		}
		defer items.release()
		if !items.call(3, uintptr(unsafe.Pointer(&count))) || count > 256 {
			return watchTerminalHelperResult{Problem: "terminal-input-unavailable"}
		}
		var panes []*watchUIAObject
		var input *watchUIAObject
		ambiguousPane := false
		for i := int32(0); i < count; i++ {
			var item *watchUIAObject
			if !items.call(4, uintptr(i), uintptr(unsafe.Pointer(&item))) || item == nil {
				return watchTerminalHelperResult{Problem: "terminal-input-changed"}
			}
			defer item.release()
			if class, _ := item.stringProperty(30); class == "TermControl" {
				panes = append(panes, item)
				help, _ := item.stringProperty(31)
				if help == title || help == matchedName || (watchComparableTitle(help) != "" && (strings.EqualFold(watchComparableTitle(help), watchComparableTitle(title)) || strings.EqualFold(watchComparableTitle(help), watchComparableTitle(matchedName)))) {
					if input != nil {
						ambiguousPane = true
					}
					input = item
				}
			}
		}
		if ambiguousPane {
			return watchTerminalHelperResult{Problem: "terminal-input-ambiguous"}
		}
		if input == nil && len(panes) == 1 {
			input = panes[0]
		}
		foreground, _, _ := watchUser.NewProc("GetForegroundWindow").Call()
		if input == nil || foreground != s.HWND || !watchTerminalOwnerMatchesConsole(s, consoleHWND, false) || !pattern.call(6, uintptr(unsafe.Pointer(&selected))) || selected == 0 {
			return watchTerminalHelperResult{Problem: "terminal-input-changed"}
		}
		var focused int32
		if !input.call(3) || !input.call(26, uintptr(unsafe.Pointer(&focused))) || focused == 0 {
			return watchTerminalHelperResult{Problem: "terminal-input-focus-unconfirmed"}
		}
	}
	return watchTerminalHelperResult{TabIndex: index + 1, TabCount: len(names), TabName: matchedName}
}
