//go:build windows

package main

import (
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWatchSavedPositionAndMonitorRecovery(t *testing.T) {
	monitors := []watchMonitor{
		{Device: "main", Primary: true, Work: watchRect{0, 0, 1920, 1040}},
		{Device: "portrait", Work: watchRect{-1080, -400, 0, 1480}},
	}
	s := watchSettings{Monitor: "main", Position: &watchPoint{-900, -200}}
	m := watchPositionMonitor(monitors, s)
	if m.Device != "portrait" {
		t.Fatal("drag across monitors did not choose destination")
	}
	if got := watchPanelPosition(m.Work, 360, 500, s.Position); got != *s.Position {
		t.Fatalf("saved position moved: %v", got)
	}
	// Adding rows must not pull a saved panel up from the bottom.
	if got := watchPanelPosition(m.Work, 360, 900, &watchPoint{-200, 1200}); got != (watchPoint{-360, 1200}) {
		t.Fatalf("bad clamp: %v", got)
	}
	if got := watchPanelPosition(m.Work, 360, 900, &watchPoint{-360, 1479}); got.Y != 1480-34 {
		t.Fatalf("header out of reach: %v", got)
	}
	// Removing a monitor recovers the window on the remaining display.
	m = watchPositionMonitor(monitors[:1], s)
	if got := watchPanelPosition(m.Work, 360, 500, s.Position); got != (watchPoint{0, 0}) {
		t.Fatalf("off-screen recovery: %v", got)
	}
	// Reset clears the custom position and restores the selected monitor's corner.
	s.Position = nil
	m = watchPositionMonitor(monitors, s)
	if got := watchPanelPosition(m.Work, 360, 500, s.Position); got != (watchPoint{1548, 528}) {
		t.Fatalf("reset: %v", got)
	}
}

func TestWatchPositionPersists(t *testing.T) {
	dir := t.TempDir()
	want := watchSettings{Monitor: "portrait", Position: &watchPoint{-900, 125}, IncludedDesktops: []string{"two"}}
	if err := saveWatchSettings(dir, want); err != nil {
		t.Fatal(err)
	}
	got := loadWatchSettings(dir)
	if got.Position == nil || *got.Position != *want.Position || got.Monitor != want.Monitor || len(got.IncludedDesktops) != 1 {
		t.Fatalf("settings lost: %+v", got)
	}
}

func TestWatchHeaderDragAreaMatchesEmptyHeaderAndExcludesButtons(t *testing.T) {
	for _, pt := range []struct{ x, y int }{
		{0, 0}, {48, 16}, {95, 16}, // Agents title zone
		{240, 16}, {236, 0}, {244, 33}, // empty gap between Shelf badge and Settings
	} {
		if !watchHeaderDragArea(pt.x, pt.y) {
			t.Fatalf("expected (%d,%d) to be draggable caption area", pt.x, pt.y)
		}
	}
	for _, pt := range []struct{ x, y int }{
		{120, 0}, {120, 16}, {120, 33}, // Recents (full height)
		{190, 16}, // Shelf + badge
		{280, 16}, // Settings
		{335, 16}, {359, 0}, // Hide including top-right corner
		{50, 34}, // first session row
		{-1, 10}, {360, 10}, {10, -1},
	} {
		if watchHeaderDragArea(pt.x, pt.y) {
			t.Fatalf("expected (%d,%d) to stay interactive client area", pt.x, pt.y)
		}
	}
}

func TestWatchQueueShellUpdateNeverBlocksAndPreservesTrayCount(t *testing.T) {
	ch := make(chan watchShellUpdate, 1)
	start := time.Now()
	watchQueueShellUpdate(ch, watchShellUpdate{
		flashes:      map[uintptr]bool{1: true},
		taskbar:      map[uintptr]uint32{1: 8},
		stoppedCount: 3,
		updateTray:   true,
	})
	// Simulate a blocked Explorer worker while 50 more UI ticks arrive without tray count changes.
	for i := 0; i < 50; i++ {
		watchQueueShellUpdate(ch, watchShellUpdate{
			flashes:      map[uintptr]bool{2: true},
			taskbar:      map[uintptr]uint32{2: 4},
			stoppedCount: 3,
			updateTray:   false,
		})
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("shell update queue blocked UI thread: %v", elapsed)
	}
	got := <-ch
	if !got.flashes[2] || got.taskbar[2] != 4 {
		t.Fatalf("did not retain latest shell snapshot: %+v", got)
	}
	if !got.updateTray || got.stoppedCount != 3 {
		t.Fatalf("lost pending tray tooltip update across coalescing: %+v", got)
	}
}

func TestWatchBackgroundCommandRunsAtNormalPriority(t *testing.T) {
	cmd := watchBackgroundCommand("agents-cli.exe", []string{"watch", "run"}, nil)
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow {
		t.Fatal("watcher must remain hidden/detached")
	}
	if cmd.SysProcAttr.CreationFlags&windows.DETACHED_PROCESS == 0 {
		t.Fatal("watcher missing DETACHED_PROCESS")
	}
	if cmd.SysProcAttr.CreationFlags&windows.BELOW_NORMAL_PRIORITY_CLASS != 0 {
		t.Fatal("panel process must not run at BELOW_NORMAL_PRIORITY_CLASS")
	}
	if cmd.SysProcAttr.CreationFlags&windows.NORMAL_PRIORITY_CLASS == 0 {
		t.Fatal("panel process must explicitly request NORMAL_PRIORITY_CLASS")
	}
}

func TestWatchCompactModeDefaultsOnAndPersistsOff(t *testing.T) {
	dir := t.TempDir()
	if !loadWatchSettings(dir).CompactMode {
		t.Fatal("fresh watcher settings should default to compact mode")
	}
	if !(&watchApp{}).currentSettings().CompactMode {
		t.Fatal("nil settings fallback should default to compact mode")
	}
	s := loadWatchSettings(dir)
	s.CompactMode = false
	if err := saveWatchSettings(dir, s); err != nil {
		t.Fatal(err)
	}
	if loadWatchSettings(dir).CompactMode {
		t.Fatal("explicit compact_mode=false was not preserved")
	}
}
