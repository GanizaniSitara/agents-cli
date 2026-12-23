// agents-cli on macOS: list, read, message, wait on and stop agent sessions
// running in Terminal.app tabs or tmux panes. The floating watch panel, shelf
// and virtual-desktop features are Windows-only.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
)

// Stamped via -ldflags, so `agents-cli version` can say which commit a given
// host is running.
var (
	buildCommit = "unknown"
	buildTime   = "unknown"
)

// exitStatus reports a result that was already emitted but must still end
// the process with a non-zero code (stop that left a survivor, wait timeout).
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

var windowsOnly = map[string]bool{
	"watch": true, "_watch-worker": true, "shelf": true, "_shelf-send": true, "park": true,
	"unpark": true, "shelve": true, "feed": true, "master": true, "mute": true, "unmute": true,
	"adopt": true, "_attach": true,
}

func main() {
	err := run(os.Args[1:])
	var status exitStatus
	switch {
	case err == nil:
	case errors.As(err, &status):
		os.Exit(int(status))
	default:
		emitError(err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" ||
		(len(args) > 1 && (args[1] == "--help" || args[1] == "-h")) {
		printHelp()
		return nil
	}
	if windowsOnly[args[0]] {
		return fmt.Errorf("%s is Windows-only; on macOS use ls, tail, send, key, wait, name, stop, stops, sends", args[0])
	}
	switch args[0] {
	case "version", "--version":
		binary, err := os.Executable()
		if err != nil {
			binary = "unknown"
		}
		emit(map[string]interface{}{
			"commit": buildCommit, "built": buildTime, "binary": binary, "backend": "terminal+tmux",
			"go": runtime.Version(), "platform": runtime.GOOS + "/" + runtime.GOARCH,
		})
		return nil
	case "ls":
		return cmdLs(args[1:])
	case "tail":
		return cmdTail(args[1:])
	case "send":
		return cmdSend(args[1:])
	case "key":
		return cmdKey(args[1:])
	case "wait":
		return cmdWait(args[1:])
	case "name":
		return cmdName(args[1:])
	case "stop":
		return cmdStop(args[1:])
	case "stops":
		return cmdStops(args[1:])
	case "sends":
		return cmdSends(args[1:])
	}
	return fmt.Errorf("unknown command %q (try `agents-cli help`)", args[0])
}

func emit(value interface{}) {
	encoded, _ := json.MarshalIndent(value, "", "  ")
	fmt.Println(string(encoded))
}

func emitError(err error) {
	emit(map[string]interface{}{"error": map[string]string{"code": "agents_command_failed", "message": err.Error()}})
}

func printHelp() {
	fmt.Print(`agents-cli - list, read and drive agent sessions in Terminal.app tabs and tmux panes

EXAMPLES
  agents-cli ls
  agents-cli tail 1234 --lines 20
  agents-cli send 1234 "Check the latest test result"
  agents-cli key 1234 enter

COMMANDS
  ls    [--tool T] [--all] [--fast]        live Terminal/tmux agent sessions + launch-info
  tail  <ref> [--lines N] [--above N] [--history]
                                           Terminal tab or tmux pane text (read-only)
  send  <ref> --stdin | "text" [--no-enter] [--force]
                                           type text, confirm its echo, then press Enter
  key   <ref> enter|escape|ctrl-c|ctrl-u|tab|up|down|backspace
  wait  <ref> [--idle-for 10s] [--timeout 10m] [--match REGEX] [--poll 1s]
  name  <ref> "label"                       label a session (persists by pid + start time)
  stop  <ref> [--confirm <pid>] [--close-window]
                                           preview, or kill the session's process tree (logged)
  stops [--since 7d]                       read the stop log
  sends [--since 1d] [--limit 50]          read the send/key log (metadata only)
  version

<ref> is a pid (launcher root or agent), a Terminal window id, a tty (ttys006), a tmux
target, a launch-info task slug, 'self', or a unique substring of the name, title or
command line. Command data is JSON; help is text. The watch panel, shelf, feed, park,
mute and adopt commands are Windows-only.
`)
}
