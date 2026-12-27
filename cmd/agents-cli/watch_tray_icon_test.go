//go:build windows

package main

import "testing"

func TestWatchTrayIconRetriesUntilExplorerReturns(t *testing.T) {
	explorer, known, shown := false, false, -1
	icon := watchTrayIcon{update: func(count int, op uintptr) bool {
		if !explorer || (op == 0) == known {
			return false
		}
		known, shown = true, count
		return true
	}}
	icon.retry()
	icon.set(3)
	if icon.present {
		t.Fatal("icon reported present without Explorer")
	}
	explorer = true
	icon.retry()
	if !icon.present || shown != 3 {
		t.Fatalf("after Explorer returned: present=%v count=%d, want true and 3", icon.present, shown)
	}
	icon.set(4)
	if shown != 4 {
		t.Fatalf("count = %d, want 4", shown)
	}
	known = false // Explorer restarted
	icon.set(5)
	if !icon.present || shown != 5 {
		t.Fatalf("after Explorer restarted: present=%v count=%d, want true and 5", icon.present, shown)
	}
}
