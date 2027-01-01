//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type recentSession struct {
	Conversation string `json:"conversation"`
	Directory    string `json:"directory"`
	Profile      string `json:"profile"`
}

func captureRecentSession(s watchSample, lines []string) *recentSession {
	var r recentSession
	switch s.Tool {
	case "vibe":
		return vibeRecent(s.AgentPID)
	case "claude":
		base, record, err := claudeSessionRecord(s)
		if err != nil {
			return nil
		}
		r = recentSession{record.SessionID, record.Cwd, base}
	case "codex":
		r.Conversation = firstNonEmpty(resumeThread(commandLine(s.AgentPID)), s.ThreadID, s.SessionID, shelfStatusID(shelfStatusPanel(lines)))
		if r.Conversation == "" {
			r.Conversation = completedThread(s, lines, "", time.Now())
		}
		if r.Conversation == "" {
			return nil
		}
		r.Profile = s.Home
		r.Directory = shelfWorkingDirectory(s.AgentPID)
	default:
		return nil
	}
	if len(r.Conversation) != 36 || shelfUUID.FindString(r.Conversation) != r.Conversation || !filepath.IsAbs(r.Profile) || !filepath.IsAbs(r.Directory) {
		return nil
	}
	return &r
}

func vibeJournal(profile, id string) (*recentSession, error) {
	var meta struct {
		ID        string `json:"session_id"`
		Directory string `json:"origin_directory"`
		Parent    string `json:"parent_session_id"`
	}
	if len(id) != 36 || shelfUUID.FindString(id) != id || !filepath.IsAbs(profile) {
		return nil, errors.New("Invalid Vibe journal identity")
	}
	b, err := os.ReadFile(filepath.Join(profile, "logs", "session", "unified", id, "meta.json"))
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(b, &meta) != nil || meta.ID != id || meta.Parent != "" || !filepath.IsAbs(meta.Directory) {
		return nil, errors.New("Invalid Vibe journal metadata")
	}
	return &recentSession{id, meta.Directory, profile}, nil
}

func vibeActiveSession(pid uint32, processes procMap) (string, string) {
	if pid == 0 {
		return "", ""
	}
	profile := envVar(pid, "VIBE_HOME")
	if profile == "" {
		home := envVar(pid, "USERPROFILE")
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home == "" {
			return "", ""
		}
		profile = filepath.Join(home, ".vibe")
	}
	if !filepath.IsAbs(profile) {
		return "", ""
	}
	if processes == nil {
		var err error
		processes, err = snapshot()
		if err != nil {
			return "", ""
		}
	}
	children := processes.descendants(pid)
	active := filepath.Join(profile, "logs", "session", "active")
	files, err := os.ReadDir(active)
	if err != nil {
		return "", ""
	}
	bestID := ""
	bestRaw := ""
	var bestTime time.Time
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), ".lock.json")
		if !ok || len(id) != 36 || shelfUUID.FindString(id) != id {
			continue
		}
		var lease struct {
			AcquiredAt string `json:"acquired_at"`
			PID        uint32 `json:"process_id"`
			ID         string `json:"session_id"`
		}
		b, err := os.ReadFile(filepath.Join(active, f.Name()))
		if err != nil || json.Unmarshal(b, &lease) != nil || lease.ID != id || (lease.PID != pid && !slices.Contains(children, lease.PID)) {
			continue
		}
		if metaBytes, err := os.ReadFile(filepath.Join(profile, "logs", "session", "unified", id, "meta.json")); err == nil {
			var meta struct {
				Parent string `json:"parent_session_id"`
			}
			if json.Unmarshal(metaBytes, &meta) == nil && meta.Parent != "" {
				continue
			}
		}
		acqTime, _ := time.Parse(time.RFC3339Nano, lease.AcquiredAt)
		if bestID == "" || acqTime.After(bestTime) || (acqTime.Equal(bestTime) && lease.AcquiredAt > bestRaw) {
			bestID, bestTime, bestRaw = id, acqTime, lease.AcquiredAt
		}
	}
	if bestID == "" {
		return "", ""
	}
	return profile, bestID
}

func vibeManualTitle(profile, id string) string {
	if len(id) != 36 || shelfUUID.FindString(id) != id || !filepath.IsAbs(profile) {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(profile, "logs", "session", "unified", id, "meta.json"))
	if err != nil {
		return ""
	}
	var meta struct {
		ID          string `json:"session_id"`
		Title       string `json:"title"`
		TitleSource string `json:"title_source"`
	}
	if json.Unmarshal(b, &meta) != nil || meta.ID != id || meta.TitleSource != "manual" || !watchValidName(meta.Title) {
		return ""
	}
	return meta.Title
}

func applyVibeManualTitle(s *Session, profile, id string, captionRead bool) {
	if s == nil || s.Tool != "vibe" || s.ReadOnly || s.AgentPID == 0 {
		return
	}
	title := vibeManualTitle(profile, id)
	if title == "" {
		return
	}
	if captionRead && s.Title != "" && !watchRenameTitleEquivalent("vibe", s.Title, title) {
		return
	}
	name := shortSessionName(title)
	s.Name = name
	s.FullName = ""
	s.NameWarning = ""
	if name != title {
		s.FullName = title
	}
}

func resolveVibeManualTitle(s *Session, processes procMap, captionRead bool) {
	if s == nil || s.Tool != "vibe" || s.ReadOnly || s.AgentPID == 0 {
		return
	}
	profile, id := vibeActiveSession(s.AgentPID, processes)
	applyVibeManualTitle(s, profile, id, captionRead)
}

func vibeRecent(pid uint32) *recentSession {
	profile, id := vibeActiveSession(pid, nil)
	if profile == "" || id == "" {
		return nil
	}
	record, err := vibeJournal(profile, id)
	if err != nil {
		return nil
	}
	return record
}

func recentShelfMatch(event feedEvent, entries []shelfEntry) string {
	closed, err := time.Parse(time.RFC3339Nano, event.Time)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.Tool != event.Tool || e.Conversation == "" || e.State != "shelved" {
			continue
		}
		if event.Reopen != nil {
			if len(e.Env) == 1 {
				_, profile, ok := strings.Cut(e.Env[0], "=")
				if ok && e.Conversation == event.Reopen.Conversation && strings.EqualFold(profile, event.Reopen.Profile) {
					return e.ID
				}
			}
		} else if e.Source.PID == event.PID && !closed.Before(e.Saved) && closed.Sub(e.Saved) < time.Minute {
			return e.ID
		}
	}
	return ""
}

func reopenRecent(dir string, event feedEvent) error {
	r := event.Reopen
	if r == nil || len(r.Conversation) != 36 || shelfUUID.FindString(r.Conversation) != r.Conversation || !filepath.IsAbs(r.Directory) || !filepath.IsAbs(r.Profile) {
		return errors.New("No verified resume record for this session")
	}
	e := shelfEntry{Tool: event.Tool, Name: event.Name, Conversation: r.Conversation, Directory: r.Directory, State: "shelved", Saved: time.Now()}
	switch event.Tool {
	case "vibe":
		journal, err := vibeJournal(r.Profile, r.Conversation)
		if err != nil {
			return err
		}
		if !strings.EqualFold(filepath.Clean(journal.Directory), filepath.Clean(r.Directory)) {
			return errors.New("Vibe journal working directory changed")
		}
		e.Env = []string{"VIBE_HOME=" + r.Profile}
		e.Args = []string{"--workdir", r.Directory, "--resume", r.Conversation}
	case "codex":
		e.Env = []string{"CODEX_HOME=" + r.Profile}
		e.Args = []string{"resume", r.Conversation}
	case "claude":
		e.Env = []string{"CLAUDE_CONFIG_DIR=" + r.Profile}
		e.Args = []string{"--resume", r.Conversation}
	default:
		return errors.New("This harness has no native resume action")
	}
	if event.Tool != "vibe" {
		if _, err := shelfTranscript(e); err != nil {
			return err
		}
	}
	exe, err := exec.LookPath(event.Tool + ".exe")
	if err != nil && event.Tool == "claude" {
		if shim, lookup := exec.LookPath("claude.cmd"); lookup == nil {
			exe, err = exec.LookPath(filepath.Join(filepath.Dir(shim), "node_modules", "@anthropic-ai", "claude-code", "bin", "claude.exe"))
		}
	}
	if err != nil {
		return err
	}
	e.Exe = exe
	key := sha256.Sum256([]byte(e.Tool + "\x00" + strings.ToLower(e.Env[0]) + "\x00" + strings.ToLower(e.Conversation)))
	e.ID = fmt.Sprintf("%x", key[:16])
	stateDir := filepath.Join(dir, "recents")
	if err := shelfUpdate(stateDir, func(entries *[]shelfEntry) error {
		for i := range *entries {
			if (*entries)[i].ID == e.ID {
				e.ResumedPID, e.ResumedStart = (*entries)[i].ResumedPID, (*entries)[i].ResumedStart
				(*entries)[i] = e
				return nil
			}
		}
		*entries = append(*entries, e)
		return nil
	}); err != nil {
		return err
	}
	return shelfResume(stateDir, e.ID)
}
