//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"strconv"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var errShelfResumed = errors.New("Session is already open")

func shelfResumeAndPresent(dir, id string) error {
	if err := shelfResume(dir, id); err != nil && !errors.Is(err, errShelfResumed) {
		return err
	}
	entries, err := shelfRead(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.ID != id {
			continue
		}
		b, _ := json.Marshal(e)
		out, err := runHelperInput(string(b), "shelf-present", strconv.FormatUint(uint64(e.ResumedPID), 10))
		if err == nil && len(out) > 0 {
			err = helperErr(out)
		}
		return err
	}
	return errors.New("Resume entry disappeared")
}

// Show the new console on its launch desktop without activating it.
func shelfPresent(e shelfEntry) error {
	if !shelfAlive(e.ResumedPID, e.ResumedStart) {
		return errors.New("Resumed process exited; inspect Shelf before retrying")
	}
	until := time.Now().Add(5 * time.Second)
	for {
		if err := attach(e.ResumedPID); err == nil {
			break
		}
		if time.Now().After(until) {
			return errors.New("Resumed process has no console yet; entry retained")
		}
		time.Sleep(100 * time.Millisecond)
	}
	defer pFreeConsole.Call()
	hwnd, _, _ := k32.NewProc("GetConsoleWindow").Call()
	if hwnd == 0 {
		return errors.New("Resumed console is unavailable")
	}
	if watchValidName(e.Name) {
		k32.NewProc("SetConsoleTitleW").Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(e.Name))))
	}
	target := watchCurrentDesktop()
	manager, release := openWatchDesktopManager()
	defer release()
	// With one desktop the window cannot be elsewhere, and the fallback
	// "single-desktop" ID would never equal the window's GUID.
	if desktops := watchDesktops(); manager != nil && target != "" && len(desktops) > 1 {
		actual, _ := windowWatchDesktop(manager, hwnd, desktops)
		if actual != "" && actual != target {
			return errors.New("This session is open on another desktop. Select it in the watcher")
		}
	}
	visible, _, _ := watchUser.NewProc("IsWindowVisible").Call(hwnd)
	minimized, _, _ := watchUser.NewProc("IsIconic").Call(hwnd)
	if visible == 0 || minimized != 0 {
		watchUser.NewProc("ShowWindowAsync").Call(hwnd, 4) // SW_SHOWNOACTIVATE
	}
	for {
		visible, _, _ := watchUser.NewProc("IsWindowVisible").Call(hwnd)
		minimized, _, _ := watchUser.NewProc("IsIconic").Call(hwnd)
		if visible != 0 && minimized == 0 {
			// Raise above ordinary windows without moving, resizing or taking focus.
			ok, _, err := watchUser.NewProc("SetWindowPos").Call(hwnd, 0, 0, 0, 0, 0, 0x13)
			if ok == 0 {
				return err
			}
			return nil
		}
		if time.Now().After(until) {
			return errors.New("Resumed console did not become visible")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
