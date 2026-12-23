//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"golang.org/x/sys/windows"
)

func subscriptionFileTail(path string, limit int64) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	if info.Size() > limit {
		if _, err = f.Seek(-limit, io.SeekEnd); err != nil {
			return nil
		}
	}
	b, _ := io.ReadAll(io.LimitReader(f, limit))
	return b
}

func resumeThread(cmd string) string {
	args, err := windows.DecomposeCommandLine(cmd)
	if err != nil {
		return ""
	}
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--no-daemon", "--dangerously-bypass-approvals-and-sandbox", "--no-alt-screen":
		case "-m", "--model", "-c", "--config", "-s", "--sandbox", "-a", "--ask-for-approval", "-p", "--profile", "-C", "--cd":
			i++ // An option value is never a subcommand.
		case "resume":
			if i+1 < len(args) && subscriptionUUID.MatchString(args[i+1]) {
				return args[i+1]
			}
			return ""
		default:
			return ""
		}
	}
	return ""
}

func normalizedWords(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ")
}

// A title only selects a candidate. Require a recent completed turn and
// matching rendered output before treating an anonymous TUI as that worker.
func completedThread(s watchSample, lines []string, master string, now time.Time) string {
	if s.Home == "" || !filepath.IsAbs(s.Home) || s.Title == "" {
		return ""
	}
	names := map[string]string{}
	days := map[string]map[string]bool{}
	for _, line := range bytes.Split(subscriptionFileTail(filepath.Join(s.Home, "session_index.jsonl"), 512<<10), []byte{'\n'}) {
		var entry struct {
			ID      string
			Name    string    `json:"thread_name"`
			Updated time.Time `json:"updated_at"`
		}
		if json.Unmarshal(line, &entry) == nil && subscriptionUUID.MatchString(entry.ID) {
			names[entry.ID] = entry.Name
			if !entry.Updated.IsZero() {
				if days[entry.ID] == nil {
					days[entry.ID] = map[string]bool{}
				}
				days[entry.ID][entry.Updated.Local().Format("2006/01/02")] = true
			}
		}
	}
	title := strings.TrimSpace(strings.SplitN(s.Title, " | ", 2)[0])
	id := ""
	for k, v := range names {
		if strings.EqualFold(v, title) {
			if id != "" {
				return ""
			}
			id = k
		}
	}
	if id == "" || strings.EqualFold(id, master) {
		return id
	}
	dates := days[id]
	if dates == nil {
		dates = map[string]bool{}
	}
	for day := 0; day < 7; day++ {
		dates[now.Local().AddDate(0, 0, -day).Format("2006/01/02")] = true
	}
	var latest rolloutTurn
	ambiguous := false
	for date := range dates {
		dir := filepath.Join(s.Home, "sessions", date)
		files, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return ""
		}
		for _, file := range files {
			if file.IsDir() || !strings.HasPrefix(file.Name(), "rollout-") || !strings.HasSuffix(file.Name(), "-"+id+".jsonl") {
				continue
			}
			turn := lastRolloutTurn(filepath.Join(dir, file.Name()))
			if turn.at.IsZero() {
				return ""
			}
			if turn.at.After(latest.at) {
				latest, ambiguous = turn, false
			} else if turn.at.Equal(latest.at) && (turn.kind != latest.kind || turn.answer != latest.answer) {
				ambiguous = true
			}
		}
	}
	age := now.Sub(latest.at)
	if ambiguous || latest.kind != "task_complete" || age < 0 || age > 2*time.Minute {
		return ""
	}
	answer := " " + normalizedWords(latest.answer) + " "
	for _, line := range lines {
		w := normalizedWords(line)
		if len(strings.Fields(w)) >= 8 && len(w) >= 40 && strings.Contains(answer, " "+w+" ") {
			return id
		}
	}
	return ""
}

type rolloutTurn struct {
	at           time.Time
	kind, answer string
}

func lastRolloutTurn(path string) rolloutTurn {
	data := bytes.Split(subscriptionFileTail(path, 256<<10), []byte{'\n'})
	for i := len(data) - 1; i >= 0; i-- {
		var rec struct {
			Timestamp time.Time
			Type      string
			Payload   struct {
				Type   string
				Answer string `json:"last_agent_message"`
			}
		}
		if json.Unmarshal(data[i], &rec) == nil && rec.Type == "event_msg" && (rec.Payload.Type == "task_started" || rec.Payload.Type == "task_complete") {
			return rolloutTurn{rec.Timestamp, rec.Payload.Type, rec.Payload.Answer}
		}
	}
	return rolloutTurn{}
}

func mirrorCompletion(lines []string) string {
	nonblank := 0
	for i := len(lines) - 1; i >= 0 && nonblank < 10; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		nonblank++
		if strings.HasPrefix(l, "Worked for ") && strings.Contains(l, "•") {
			return l
		}
	}
	return ""
}

func subscriptionAudit(dir string, ev masterEvent, disposition string) {
	path := filepath.Join(dir, "master-dispositions.jsonl")
	if info, err := os.Stat(path); err == nil && info.Size() > 1<<20 {
		_ = os.Rename(path, path+".previous")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	_ = json.NewEncoder(f).Encode(map[string]any{"time": time.Now().UTC(), "event": ev.ID, "pid": ev.Session.PID, "disposition": disposition})
}
