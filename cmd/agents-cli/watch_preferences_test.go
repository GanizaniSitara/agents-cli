//go:build windows

package main

import (
	"runtime"
	"testing"
	"unsafe"
)

func TestPreferencesSearchAndChange(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var p watchPreferences
	included := false
	p.prepare(0, func() []watchPreference {
		value := "On"
		if included {
			value = "Off"
		}
		return []watchPreference{{"Navigation", "Skip sessions with errors", "quota credits", value, func() { included = !included }}, {"Appearance", "Compact rows", "density", "Off", nil}}
	})
	if p.window == 0 || p.search == 0 || p.results == 0 {
		t.Fatal("settings controls missing")
	}
	defer watchUser.NewProc("DestroyWindow").Call(p.window)
	p.visible = true
	preferenceSend(p.nav, 0x186, 2, 0)
	preferenceSend(p.window, 0x111, 1<<16|11, p.nav)
	if len(p.matches) != 1 || p.matches[0].label != "Compact rows" {
		t.Fatal("category selection failed")
	}
	watchUser.NewProc("SetWindowTextW").Call(p.search, uintptr(unsafe.Pointer(prefText("credits"))))
	if len(p.matches) != 1 || p.matches[0].label != "Skip sessions with errors" {
		t.Fatal("cross-category search failed")
	}
	preferenceSend(p.check, 0xf5, 0, 0)
	if !included || p.matches[0].value != "Off" {
		t.Fatal("checkbox did not apply")
	}
	watchUser.NewProc("SetWindowTextW").Call(p.search, uintptr(unsafe.Pointer(prefText(""))))
	if len(p.matches) != 1 || p.matches[0].group != "Appearance" {
		t.Fatal("clear did not restore category")
	}
}

func TestNextSessionIncludesErrorsWhenEnabled(t *testing.T) {
	dir := t.TempDir()
	settings := loadWatchSettings(dir)
	if settings.IncludeErrorSessions {
		t.Fatal("fresh settings should skip errors")
	}
	settings.IncludeErrorSessions = true
	if err := saveWatchSettings(dir, settings); err != nil {
		t.Fatal(err)
	}
	rows := []watchEntry{{Parked: true, Sample: watchSample{Session: Session{PID: 10, State: "error"}}}, {Sample: watchSample{Session: Session{PID: 20, State: "error"}}}}
	frame := newWatchPanelFrame(rows, nil, 0, 2, false)
	frame.IncludeErrors = loadWatchSettings(dir).IncludeErrorSessions
	for _, active := range []uint32{0, 30} {
		p, ok := watchNextAttentionTarget(frame, "here", active, 0)
		if !ok || p.Row.Sample.PID != 20 {
			t.Fatalf("active %d: expected only unparked error", active)
		}
	}
}
