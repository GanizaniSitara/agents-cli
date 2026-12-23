package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Terminal.app is driven through AppleScript, tmux through its own CLI. Both
// are keyed by the pane/tab tty, which every process in the session shares.

const (
	defaultTailLimit = 400
	maxTailLimit     = 2000
)

type terminalTab struct {
	WindowID, TabIndex, TabCount, ProcessCount int
	TTY, Title, CustomTitle                    string
	Bounds                                     []int
}

type tmuxPane struct {
	Target, SessionName, PaneID, TTY, Title string
	PanePID                                 int
}

func tmuxBin() string {
	if p := os.Getenv("AGENTS_CLI_TMUX"); p != "" {
		return p
	}
	if p, err := exec.LookPath("tmux"); err == nil {
		return p
	}
	return "/opt/homebrew/bin/tmux"
}

// Shared tab lookup: a window id pins the tab exactly; without one, dead
// "[Process completed]" tabs (no processes) are skipped because macOS recycles
// their /dev/ttysNNN for new tabs.
const appleFindTab = `
on findTab(targetTTY, targetWid)
  tell application "Terminal"
    repeat with w in windows
      if targetWid is 0 or (id of w) is targetWid then
        repeat with t in tabs of w
          set ttty to ""
          try
            set ttty to tty of t as text
          end try
          set pcount to 0
          try
            set pcount to count of (processes of t)
          end try
          if ttty is targetTTY and (targetWid is not 0 or pcount > 0) then return t
        end repeat
      end if
    end repeat
  end tell
  return missing value
end findTab
`

const appleListTabs = `
if application "Terminal" is not running then return ""
set sep to character id 31
set outLines to {}
tell application "Terminal"
  repeat with w in windows
    set wid to id of w as text
    set wname to ""
    try
      set wname to name of w as text
    end try
    set bstr to ""
    try
      set b to bounds of w
      set bstr to (item 1 of b as text) & "," & (item 2 of b as text) & "," & (item 3 of b as text) & "," & (item 4 of b as text)
    end try
    set tlist to tabs of w
    set tcount to count of tlist
    repeat with idx from 1 to tcount
      set t to item idx of tlist
      set ttty to ""
      try
        set ttty to tty of t as text
      end try
      set pcount to 0
      try
        set pcount to count of (processes of t)
      end try
      set ctitle to ""
      try
        set ctitle to custom title of t as text
      end try
      set end of outLines to wid & sep & (idx as text) & sep & (tcount as text) & sep & ttty & sep & (pcount as text) & sep & bstr & sep & ctitle & sep & wname
    end repeat
  end repeat
end tell
set AppleScript's text item delimiters to linefeed
return outLines as text
`

// Plain "contents of t" returns the tab reference; the text lives in the
// tab's contents/history properties.
const appleReadTab = `
on run argv
  set t to my findTab(item 1 of argv, (item 3 of argv) as integer)
  if t is missing value then return ""
  tell application "Terminal"
    if (item 2 of argv) is "history" then return history of (contents of t)
    return contents of (contents of t)
  end tell
end run
` + appleFindTab

const appleDoScript = `
on run argv
  set t to my findTab(item 1 of argv, (item 3 of argv) as integer)
  if t is missing value then error "Live Terminal tab not found for " & (item 1 of argv)
  tell application "Terminal" to do script (item 2 of argv) in t
  return "ok"
end run
` + appleFindTab

const appleSetTitle = `
on run argv
  set t to my findTab(item 1 of argv, (item 3 of argv) as integer)
  if t is missing value then return ""
  tell application "Terminal"
    set title displays custom title of t to true
    set custom title of t to (item 2 of argv)
  end tell
  return "ok"
end run
` + appleFindTab

const appleCloseWindow = `
on run argv
  set targetId to (item 1 of argv) as integer
  tell application "Terminal"
    repeat with w in windows
      if (id of w) is targetId then
        if (count of tabs of w) is 1 then
          close w saving no
          return "closed"
        end if
        return "multi-tab"
      end if
    end repeat
  end tell
  return "not-found"
end run
`

func osascript(script string, args ...string) (string, error) {
	out, err := runTool(5*time.Second, "/usr/bin/osascript", append([]string{"-e", script}, args...)...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		return out, errors.New(strings.TrimSpace(string(exit.Stderr)))
	}
	return out, err
}

func widArg(windowID *int) string {
	if windowID == nil {
		return "0"
	}
	return strconv.Itoa(*windowID)
}

func parseTerminalTabs(out string) map[string]terminalTab {
	tabs := map[string]terminalTab{}
	for _, line := range strings.Split(out, "\n") {
		p := strings.Split(line, "\x1f")
		if len(p) < 8 {
			continue
		}
		wid, e1 := strconv.Atoi(p[0])
		idx, e2 := strconv.Atoi(p[1])
		count, e3 := strconv.Atoi(p[2])
		procs, e4 := strconv.Atoi(p[4])
		tty := normalizeTTY(p[3])
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil || procs <= 0 || tty == "" {
			continue // dead tabs may hold a tty the OS has since recycled
		}
		var bounds []int
		for _, b := range strings.Split(p[5], ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(b)); err == nil {
				bounds = append(bounds, n)
			}
		}
		if len(bounds) != 4 {
			bounds = nil
		}
		tabs[tty] = terminalTab{WindowID: wid, TabIndex: idx, TabCount: count, ProcessCount: procs, TTY: tty,
			Bounds: bounds, CustomTitle: strings.TrimSpace(p[6]), Title: strings.TrimSpace(p[7])}
	}
	return tabs
}

func queryTerminalTabs() map[string]terminalTab {
	out, err := osascript(appleListTabs)
	if err != nil {
		return map[string]terminalTab{}
	}
	return parseTerminalTabs(out)
}

func parseTmuxPanes(out string) map[string]tmuxPane {
	panes := map[string]tmuxPane{}
	for _, line := range strings.Split(out, "\n") {
		p := strings.Split(line, "\t")
		if len(p) < 5 {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(p[3]))
		tty, target := normalizeTTY(p[4]), strings.TrimSpace(p[0])
		if err != nil || tty == "" || target == "" {
			continue
		}
		pane := tmuxPane{Target: target, SessionName: strings.TrimSpace(p[1]), PaneID: strings.TrimSpace(p[2]), PanePID: pid, TTY: tty}
		if len(p) > 5 {
			pane.Title = strings.TrimSpace(p[5])
		}
		panes[tty] = pane
	}
	return panes
}

func queryTmuxPanes() map[string]tmuxPane {
	out, err := runTool(3*time.Second, tmuxBin(), "list-panes", "-a", "-F",
		"#{session_name}:#{window_index}.#{pane_index}\t#{session_name}\t#{pane_id}\t#{pane_pid}\t#{pane_tty}\t#{pane_title}")
	if err != nil {
		return map[string]tmuxPane{}
	}
	return parseTmuxPanes(out)
}

// screenLines trims trailing blank rows and keeps the last limit lines.
func screenLines(text string, limit int) []string {
	limit = max(1, min(limit, maxTailLimit))
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	out := []string{}
	for _, l := range lines {
		l = strings.TrimRight(l, " \t")
		if len(out) == 0 && strings.TrimSpace(l) == "" {
			continue
		}
		out = append(out, l)
	}
	return out
}

func readSessionText(s *macSession, history bool, limit int) []string {
	if s.TmuxTarget != "" {
		args := []string{"capture-pane", "-p", "-t", s.TmuxTarget}
		if history {
			args = append(args, "-S", fmt.Sprintf("-%d", max(limit, 200)))
		}
		out, err := runTool(4*time.Second, tmuxBin(), args...)
		if err != nil {
			return []string{}
		}
		return screenLines(out, limit)
	}
	if s.TTY == "" {
		return []string{}
	}
	field := "contents"
	if history {
		field = "history"
	}
	out, err := osascript(appleReadTab, s.TTY, field, widArg(s.WindowID))
	if err != nil {
		return []string{}
	}
	return screenLines(out, limit)
}

func terminalDoScript(tty string, windowID *int, payload string) error {
	if tty == "" {
		return errors.New("session has no Terminal tty")
	}
	if _, err := osascript(appleDoScript, tty, payload, widArg(windowID)); err != nil {
		return fmt.Errorf("Terminal input failed: %v", err)
	}
	return nil
}

func tmuxSendLiteral(target, text string) error {
	if _, err := runTool(5*time.Second, tmuxBin(), "send-keys", "-t", target, "-l", "--", text); err != nil {
		return fmt.Errorf("tmux send failed: %v", err)
	}
	return nil
}

var tmuxKeys = map[string]string{
	"enter": "Enter", "return": "Enter", "escape": "Escape", "esc": "Escape",
	"ctrl-c": "C-c", "ctrl-u": "C-u", "tab": "Tab", "up": "Up", "down": "Down", "backspace": "BSpace",
}

// Terminal.app's "do script" always delivers payload+"\r" in one write, so an
// empty payload is a bare Enter, and no other key can be sent without an Enter
// behind it (Up+Enter picks a menu item, Escape+Enter reads as Alt+Enter).
// Those keys, and typing without Enter, need a tmux session.
var errTerminalNeedsEnter = errors.New("Terminal.app input always ends with Return; only enter is supported there (run the agent in tmux for other keys and --no-enter)")

func tmuxSendKey(target, key string) error {
	name, ok := tmuxKeys[key]
	if !ok {
		return fmt.Errorf("unsupported key: %s", key)
	}
	if _, err := runTool(5*time.Second, tmuxBin(), "send-keys", "-t", target, name); err != nil {
		return fmt.Errorf("tmux key failed: %v", err)
	}
	return nil
}

func terminalSetTitle(tty string, windowID *int, title string) {
	_, _ = osascript(appleSetTitle, tty, title, widArg(windowID))
}

func closeTerminalWindow(windowID int) bool {
	out, err := osascript(appleCloseWindow, strconv.Itoa(windowID))
	return err == nil && strings.TrimSpace(out) == "closed"
}
