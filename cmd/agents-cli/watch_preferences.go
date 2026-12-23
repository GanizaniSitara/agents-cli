//go:build windows

package main

import (
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type watchPreference struct {
	group, label, keywords, value string
	change                        func()
}

func matchingPreferences(rows []watchPreference, group, query string) []watchPreference {
	words := strings.Fields(strings.ToLower(query))
	var matches []watchPreference
	for _, r := range rows {
		if len(words) == 0 && r.group != group {
			continue
		}
		haystack := strings.ToLower(r.group + " " + r.label + " " + r.keywords)
		match := true
		for _, word := range words {
			if !strings.Contains(haystack, word) {
				match = false
				break
			}
		}
		if match {
			matches = append(matches, r)
		}
	}
	return matches
}

type watchPreferences struct {
	window, search, nav, results, action, check, heading uintptr
	visible                                              bool
	group                                                string
	rows                                                 func() []watchPreference
	matches                                              []watchPreference
}

var preferenceGroups = []string{"Navigation", "Shortcuts", "Appearance", "General"}

func preferenceSend(h, msg, w, l uintptr) uintptr {
	v, _, _ := watchUser.NewProc("SendMessageW").Call(h, msg, w, l)
	return v
}

func prefText(s string) *uint16 { return windows.StringToUTF16Ptr(s) }

func (p *watchPreferences) refresh() {
	if !p.visible {
		return
	}
	var buf [256]uint16
	watchUser.NewProc("GetWindowTextW").Call(p.search, uintptr(unsafe.Pointer(&buf[0])), 256)
	query := strings.TrimSpace(windows.UTF16ToString(buf[:]))
	selected := ""
	if i := int32(preferenceSend(p.results, 0x188, 0, 0)); i >= 0 && int(i) < len(p.matches) {
		selected = p.matches[i].group + "/" + p.matches[i].label
	}
	p.matches = matchingPreferences(p.rows(), p.group, query)
	preferenceSend(p.results, 0x184, 0, 0) // LB_RESETCONTENT
	index := 0
	for i, r := range p.matches {
		label := r.label + "   ·   " + r.value
		if query != "" {
			label = r.group + "  ›  " + label
		}
		preferenceSend(p.results, 0x180, 0, uintptr(unsafe.Pointer(prefText(label))))
		if selected == r.group+"/"+r.label {
			index = i
		}
	}
	heading := p.group
	if query != "" {
		heading = "Search results"
	}
	if len(p.matches) == 0 {
		heading = "No matching settings"
	}
	watchUser.NewProc("SetWindowTextW").Call(p.heading, uintptr(unsafe.Pointer(prefText(heading))))
	preferenceSend(p.results, 0x186, uintptr(index), 0)
	p.updateAction()
}

func (p *watchPreferences) updateAction() {
	i := int32(preferenceSend(p.results, 0x188, 0, 0))
	valid := i >= 0 && int(i) < len(p.matches)
	toggle := false
	label := "Change"
	enabled := uintptr(0)
	if valid {
		r := p.matches[i]
		if r.change != nil {
			enabled = 1
		}
		toggle = r.value == "On" || r.value == "Off"
		if toggle {
			// Shortcuts may also display Off. They cycle through several bindings.
			toggle = r.group != "Shortcuts"
		}
		if toggle {
			watchUser.NewProc("SetWindowTextW").Call(p.check, uintptr(unsafe.Pointer(prefText(r.label))))
			state := uintptr(0)
			if r.value == "On" {
				state = 1
			}
			preferenceSend(p.check, 0xf1, state, 0)
		}
		if r.value == "Reset" || r.value == "Open" {
			label = r.value
		}
	}
	watchUser.NewProc("SetWindowTextW").Call(p.action, uintptr(unsafe.Pointer(prefText(label))))
	for _, control := range []uintptr{p.check, p.action} {
		show := uintptr(0)
		if valid && ((control == p.check) == toggle) {
			show = 5
		}
		watchUser.NewProc("ShowWindow").Call(control, show)
		watchUser.NewProc("EnableWindow").Call(control, enabled)
	}
}

func (p *watchPreferences) handlesMessage(msg *watchMessage) bool {
	if !p.visible {
		return false
	}
	ok, _, _ := watchUser.NewProc("IsDialogMessageW").Call(p.window, uintptr(unsafe.Pointer(msg)))
	return ok != 0
}

func (p *watchPreferences) open(owner uintptr, rows func() []watchPreference) {
	p.prepare(owner, rows)
	if p.window == 0 {
		return
	}
	p.visible = true
	p.refresh()
	watchUser.NewProc("ShowWindow").Call(p.window, 5)
	watchUser.NewProc("SetFocus").Call(p.search)
}

func (p *watchPreferences) prepare(owner uintptr, rows func() []watchPreference) {
	p.rows = rows
	if p.window == 0 {
		instance, _, _ := k32.NewProc("GetModuleHandleW").Call(0)
		proc := syscall.NewCallback(func(h uintptr, msg uint32, wp, lp uintptr) uintptr {
			switch msg {
			case 0x10: // Keep controls and their callback for the next opening.
				p.visible = false
				watchUser.NewProc("ShowWindow").Call(h, 0)
				return 0
			case 0x111:
				id, notice := wp&0xffff, wp>>16
				switch {
				case id == 2:
					watchUser.NewProc("SendMessageW").Call(h, 0x10, 0, 0)
				case id == 10 && notice == 0x300:
					p.refresh()
				case id == 11 && notice == 1:
					i := int32(preferenceSend(p.nav, 0x188, 0, 0))
					if i >= 0 && int(i) < len(preferenceGroups) {
						p.group = preferenceGroups[i]
						watchUser.NewProc("SetWindowTextW").Call(p.search, uintptr(unsafe.Pointer(prefText(""))))
						p.refresh()
					}
				case id == 12 && notice == 1:
					p.updateAction()
				case (id == 12 && notice == 2) || ((id == 13 || id == 14) && notice == 0):
					i := int32(preferenceSend(p.results, 0x188, 0, 0))
					if i >= 0 && int(i) < len(p.matches) && p.matches[i].change != nil {
						p.matches[i].change()
						p.refresh()
					}
				}
				return 0
			}
			v, _, _ := watchUser.NewProc("DefWindowProcW").Call(h, uintptr(msg), wp, lp)
			return v
		})
		name := prefText("AgentsCLIWatcherPreferences")
		cursor, _, _ := watchUser.NewProc("LoadCursorW").Call(0, 32512)
		class := watchClass{Proc: proc, Instance: instance, Cursor: cursor, Background: 16, Name: name}
		class.Size = uint32(unsafe.Sizeof(class))
		watchUser.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&class)))
		const width, height = 680, 410
		var panel watchRect
		watchUser.NewProc("GetWindowRect").Call(owner, uintptr(unsafe.Pointer(&panel)))
		anchor := watchPoint{panel.Left, panel.Top}
		area := watchPositionMonitor(watchMonitors(), watchSettings{Position: &anchor}).Work
		anchor.X = panel.Right + 8
		if anchor.X+width > area.Right {
			anchor.X = panel.Left - width - 8
		}
		pos := watchDialogPosition(area, width, height, &anchor)
		p.window, _, _ = watchUser.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(prefText("Watcher Settings"))), 0x00c80000, uintptr(pos.X), uintptr(pos.Y), 680, 410, owner, 0, instance, 0)
		if p.window == 0 {
			return
		}
		child := func(class, title string, style, x, y, w, h, id uintptr) uintptr {
			control, _, _ := watchUser.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(prefText(class))), uintptr(unsafe.Pointer(prefText(title))), 0x50000000|style, x, y, w, h, p.window, id, instance, 0)
			font, _, _ := watchGDI.NewProc("GetStockObject").Call(17)
			preferenceSend(control, 0x30, font, 1)
			return control
		}
		child("STATIC", "Search settings", 0, 14, 12, 125, 20, 0)
		p.search = child("EDIT", "", 0x810080, 14, 34, 640, 26, 10)
		p.nav = child("LISTBOX", "", 0x810101, 14, 78, 135, 248, 11)
		for _, group := range preferenceGroups {
			preferenceSend(p.nav, 0x180, 0, uintptr(unsafe.Pointer(prefText(group))))
		}
		preferenceSend(p.nav, 0x186, 0, 0)
		p.group = preferenceGroups[0]
		p.heading = child("STATIC", "Navigation", 0, 165, 78, 485, 20, 0)
		p.results = child("LISTBOX", "", 0xa10101, 165, 106, 489, 219, 12)
		p.action = child("BUTTON", "Change", 0x10000, 165, 334, 115, 27, 13)
		p.check = child("BUTTON", "", 0x10002, 165, 334, 365, 27, 14)
		child("BUTTON", "Close", 0x10000, 562, 334, 92, 27, 2)
	}
}
