//go:build windows

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func recentChoice(owner uintptr, labels []string) int {
	menu, _, _ := watchUser.NewProc("CreatePopupMenu").Call()
	if menu == 0 {
		return -1
	}
	defer watchUser.NewProc("DestroyMenu").Call(menu)
	for i, label := range labels {
		label = strings.ReplaceAll(strings.ReplaceAll(label, "\x00", ""), "&", "&&")
		watchUser.NewProc("AppendMenuW").Call(menu, 0, uintptr(i+1), uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(label))))
	}
	point := watchPoint{96, 34}
	watchUser.NewProc("ClientToScreen").Call(owner, uintptr(unsafe.Pointer(&point)))
	n, _, _ := watchUser.NewProc("TrackPopupMenu").Call(menu, 0x102, uintptr(point.X), uintptr(point.Y), 0, owner, 0)
	return int(n) - 1
}

func recentCodexMatches(profile string, event feedEvent) []recentSession {
	f, err := os.Open(filepath.Join(profile, "session_index.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	closed, err := time.Parse(time.RFC3339Nano, event.Time)
	if err != nil {
		return nil
	}
	var result []recentSession
	seen := map[string]bool{}
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		var row struct {
			ID      string
			Name    string    `json:"thread_name"`
			Updated time.Time `json:"updated_at"`
		}
		if json.Unmarshal(scan.Bytes(), &row) != nil || row.Updated.After(closed) || !strings.EqualFold(row.Name, event.Name) || seen[row.ID] {
			continue
		}
		path, err := shelfTranscript(shelfEntry{Tool: "codex", Conversation: row.ID, Env: []string{"CODEX_HOME=" + profile}})
		if err != nil {
			continue
		}
		file, err := os.Open(path)
		if err != nil {
			continue
		}
		var meta struct {
			Type    string
			Payload struct{ ID, Cwd string }
		}
		err = json.NewDecoder(file).Decode(&meta)
		file.Close()
		if err == nil && meta.Type == "session_meta" && meta.Payload.ID == row.ID && filepath.IsAbs(meta.Payload.Cwd) {
			seen[row.ID] = true
			result = append(result, recentSession{row.ID, meta.Payload.Cwd, profile})
		}
	}
	return result
}

func recentFromDisk(owner uintptr, dir string, event feedEvent) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	exe, err := recentProviderExe(event.Tool)
	if err != nil {
		return err
	}
	var args []string
	env := os.Environ()
	cwd := home
	switch event.Tool {
	case "codex":
		var matches []recentSession
		var profiles, labels []string
		for _, path := range []string{os.Getenv("CODEX_HOME"), filepath.Join(home, ".codex"), filepath.Join(home, ".codex-second")} {
			if !filepath.IsAbs(path) {
				continue
			}
			duplicate := false
			for _, existing := range profiles {
				if strings.EqualFold(existing, path) {
					duplicate = true
				}
			}
			if duplicate {
				continue
			}
			if _, err := os.Stat(filepath.Join(path, "sessions")); err != nil {
				continue
			}
			profiles = append(profiles, path)
			matches = append(matches, recentCodexMatches(path, event)...)
		}
		for _, r := range matches {
			labels = append(labels, fmt.Sprintf("%s   %s   %s", event.Name, filepath.Base(r.Profile), r.Conversation))
		}
		for _, p := range profiles {
			labels = append(labels, "Browse saved sessions in "+p)
		}
		if len(labels) == 0 {
			return fmt.Errorf("No local Codex session folders found")
		}
		n := recentChoice(owner, labels)
		if n < 0 {
			return nil
		}
		if n < len(matches) {
			event.Reopen = &matches[n]
			return reopenRecent(dir, event)
		}
		env = nil
		for _, v := range os.Environ() {
			if !strings.HasPrefix(strings.ToUpper(v), "CODEX_HOME=") {
				env = append(env, v)
			}
		}
		env = append(env, "CODEX_HOME="+profiles[n-len(matches)])
		args = []string{"resume", "--all"}
	case "opencode":
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "session", "list", "-n", "100", "--format", "json")
		cmd.Dir = home
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		b, err := cmd.Output()
		if err != nil {
			return err
		}
		var rows []struct {
			ID, Title, Directory string
			Created, Updated     int64
		}
		if err = json.Unmarshal(b, &rows); err != nil {
			return err
		}
		closed, err := time.Parse(time.RFC3339Nano, event.Time)
		if err != nil {
			return err
		}
		var labels []string
		var indices []int
		for i, r := range rows {
			if r.Created <= closed.UnixMilli() && filepath.IsAbs(r.Directory) && recentOpenCodeID.MatchString(r.ID) {
				indices = append(indices, i)
				labels = append(labels, time.UnixMilli(r.Updated).Local().Format("02 Jan 15:04")+"   "+r.Title)
				if len(labels) == 20 {
					break
				}
			}
		}
		if len(labels) == 0 {
			return fmt.Errorf("No saved OpenCode conversations found before this window closed")
		}
		n := recentChoice(owner, labels)
		if n < 0 {
			return nil
		}
		r := rows[indices[n]]
		cwd = r.Directory
		args = []string{"--session", r.ID}
	case "claude", "copilot":
		args = []string{"--resume"}
	case "vibe":
		args = []string{"--resume"}
	case "agy":
		args = []string{"agentview"}
	default:
		return fmt.Errorf("Unknown session provider")
	}
	if err != nil {
		return err
	}
	_, err = shelfStartConsole(exe, append([]string{exe}, args...), cwd, env)
	return err
}

var recentOpenCodeID = regexp.MustCompile(`^ses_[A-Za-z0-9]+$`)

func recentProviderExe(tool string) (string, error) {
	if exe, err := exec.LookPath(tool + ".exe"); err == nil {
		return exe, nil
	}
	rel := map[string]string{"opencode": "opencode-ai/node_modules/opencode-windows-x64/bin/opencode.exe", "claude": "@anthropic-ai/claude-code/bin/claude.exe", "copilot": "@github/copilot/node_modules/@github/copilot-win32-x64/copilot.exe"}[tool]
	if rel == "" {
		return "", fmt.Errorf("Cannot find installed %s executable", tool)
	}
	shim, err := exec.LookPath(tool + ".cmd")
	if err != nil {
		return "", err
	}
	return exec.LookPath(filepath.Join(filepath.Dir(shim), "node_modules", rel))
}
