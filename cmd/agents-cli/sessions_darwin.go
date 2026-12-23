package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var supportedTools = []string{"claude", "codex", "agy", "vibe", "copilot", "gemini", "opencode", "qwen"}

// Subcommands and flags of background daemons and helpers, not live sessions.
var nonSessionMarkers = []string{"app-server", "--chrome-native-host", "--mcp-server", "mcp-server"}

// macSession is one row of `ls` on macOS. PID is the launcher-recorded root
// when one is known (else the agent itself); AgentPID is the agent process.
type macSession struct {
	PID        int    `json:"pid"`
	AgentPID   int    `json:"agent_pid"`
	PGID       int    `json:"pgid"`
	Tool       string `json:"tool"`
	Kind       string `json:"kind"` // window | tmux | tty
	TTY        string `json:"tty"`
	Alive      bool   `json:"alive"`
	Source     string `json:"source"`
	CanNative  bool   `json:"can_native"`
	WindowID   *int   `json:"window_id,omitempty"`
	Bounds     []int  `json:"bounds,omitempty"`
	TmuxTarget string `json:"tmux_target,omitempty"`
	Variant    string `json:"variant,omitempty"`
	Home       string `json:"home,omitempty"`
	Name       string `json:"name,omitempty"`
	Task       string `json:"task,omitempty"`
	Title      string `json:"title,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Started    string `json:"started,omitempty"`
	State      string `json:"state,omitempty"`
	Self       bool   `json:"self,omitempty"`

	command      string
	tmuxSession  string
	startedEpoch int64
}

func (s *macSession) backend() string {
	switch {
	case s.TmuxTarget != "":
		return "tmux"
	case s.WindowID != nil:
		return "terminal"
	}
	return "tty"
}

// detectTool names the interactive agent a command line runs, or "".
func detectTool(command string) string {
	lower := strings.ToLower(command)
	for _, m := range nonSessionMarkers {
		if strings.Contains(lower, m) {
			return ""
		}
	}
	tokens := strings.Fields(command)
	detected, at := "", 0
	for i := 0; i < len(tokens) && i < 4 && detected == ""; i++ {
		base := strings.ToLower(filepath.Base(strings.TrimRight(tokens[i], ":")))
		switch {
		case base == "vibe-rs":
			detected, at = "vibe", i
		case isSupportedTool(base):
			detected, at = base, i
		case base == "node" && i+1 < len(tokens) && isSupportedTool(strings.ToLower(filepath.Base(tokens[i+1]))):
			detected, at = strings.ToLower(filepath.Base(tokens[i+1])), i+1
		}
	}
	if detected == "" {
		return ""
	}
	// One-shot print-mode helpers are not sessions; for codex -p is --profile.
	printFlags := map[string]bool{"--print": true, "--prompt": true}
	if detected != "codex" {
		printFlags["-p"] = true
	}
	for i := at + 1; i < len(tokens) && i < at+10; i++ {
		if tokens[i] == "-i" || tokens[i] == "--prompt-interactive" {
			break
		}
		if printFlags[tokens[i]] {
			return ""
		}
	}
	return detected
}

func isSupportedTool(name string) bool {
	for _, t := range supportedTools {
		if t == name {
			return true
		}
	}
	return false
}

var (
	nameFlagRe  = regexp.MustCompile(`(?:^|\s)--name(?:=|\s+)(?:"([^"]+)"|'([^']+)'|(\S+))`)
	launchCmdRe = regexp.MustCompile(`/([^/\s]+)\.launch\.command\b`)
	taskFileRe  = regexp.MustCompile(`/tasks/(?:in-progress|backlog)/([^/\s]+)\.md\b`)
	ticketIDRe  = regexp.MustCompile(`\b([A-Z][A-Z0-9]{1,7}-\d+)\b`)
)

// titleAndTask derives a display name and task slug from an agent command.
func titleAndTask(command string) (name, task string) {
	if m := nameFlagRe.FindStringSubmatch(command); m != nil {
		if n := strings.TrimSpace(firstNonEmpty(m[1], m[2], m[3])); n != "" {
			return n, n
		}
	}
	for _, re := range []*regexp.Regexp{launchCmdRe, taskFileRe} {
		if m := re.FindStringSubmatch(command); m != nil {
			return m[1], m[1]
		}
	}
	if m := ticketIDRe.FindStringSubmatch(command); m != nil {
		return m[1], ""
	}
	return "", ""
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}

// ---- launch-info and state files --------------------------------------------

type macLaunchInfo struct {
	Slug, Tool string
	PID        int
	Bounds     []int
}

func launchInfoDir() string {
	if d := os.Getenv("AGENTS_CLI_TASKS_DIR"); d != "" {
		return d
	}
	return filepath.Join(homeDir(), "tasks", "in-progress")
}

func stateDir() string {
	if d := os.Getenv("AGENTS_CLI_STATE_DIR"); d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".local", "state", "agents-cli")
}

func loadLaunchInfos() []macLaunchInfo {
	paths, _ := filepath.Glob(filepath.Join(launchInfoDir(), "*.launch-info.json"))
	sort.Strings(paths)
	var infos []macLaunchInfo
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var d struct {
			TaskSlug, Tool string
			PID            json.Number
			Bounds         []int
		}
		if json.Unmarshal(raw, &d) != nil {
			continue
		}
		pid, _ := strconv.Atoi(d.PID.String())
		li := macLaunchInfo{Slug: strings.TrimSpace(firstNonEmpty(d.TaskSlug, strings.TrimSuffix(filepath.Base(path), ".launch-info.json"))),
			Tool: strings.ToLower(strings.TrimSpace(d.Tool)), PID: pid}
		if len(d.Bounds) == 4 {
			li.Bounds = d.Bounds
		}
		infos = append(infos, li)
	}
	return infos
}

type savedName struct {
	PID          int    `json:"pid"`
	StartedEpoch int64  `json:"started_epoch"`
	Name         string `json:"name"`
	UpdatedAt    string `json:"updated_at"`
}

func nameKey(pid int, epoch int64) string { return fmt.Sprintf("%d:%d", pid, epoch) }

func loadSavedNames(dir string) map[string]savedName {
	out := map[string]savedName{}
	if raw, err := os.ReadFile(filepath.Join(dir, "names.json")); err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func readCodexProfiles() map[string]string {
	out := map[string]string{}
	raw, err := os.ReadFile(filepath.Join(stateDir(), "codex-profiles.json"))
	if err != nil {
		return out
	}
	var m map[string]string
	_ = json.Unmarshal(raw, &m)
	for path, label := range m {
		out[filepath.Clean(path)] = strings.TrimSpace(label)
	}
	return out
}

// ---- discovery ---------------------------------------------------------------

type discoverInput struct {
	procs   []rawProc
	tabs    map[string]terminalTab
	panes   map[string]tmuxPane
	infos   []macLaunchInfo
	names   map[string]savedName
	selfPID int
	live    bool // read start times, cwd, env and screens from the live system
}

func liveDiscoverInput() discoverInput {
	return discoverInput{procs: snapshotProcs(), tabs: queryTerminalTabs(), panes: queryTmuxPanes(),
		infos: loadLaunchInfos(), names: loadSavedNames(stateDir()), selfPID: os.Getpid(), live: true}
}

// discoverSessions groups agent processes by (tool, process group), keeps the
// top-level process of each group, and joins it to its Terminal tab or tmux
// pane by tty and to launch-info by an ancestor PID.
func discoverSessions(in discoverInput, fast bool, toolFilter string, includeAll bool) []macSession {
	byPID := map[int]rawProc{}
	for _, p := range in.procs {
		byPID[p.PID] = p
	}
	infoByPID := map[int]macLaunchInfo{}
	for _, li := range in.infos {
		if li.PID > 0 {
			infoByPID[li.PID] = li
		}
	}
	mine := map[int]bool{}
	for _, pid := range ancestorPIDs(in.selfPID, byPID) {
		mine[pid] = true
	}
	toolFilter = strings.ToLower(toolFilter)

	type groupKey struct {
		tool string
		pgid int
	}
	groups := map[groupKey][]rawProc{}
	var order []groupKey
	for _, p := range in.procs {
		if normalizeTTY(p.TTY) == "" && !includeAll {
			continue
		}
		tool := detectTool(p.Command)
		if tool == "" || (toolFilter != "" && tool != toolFilter) {
			continue
		}
		k := groupKey{tool, p.PGID}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], p)
	}

	var sessions []macSession
	seen := map[int]bool{}
	for _, k := range order {
		members := groups[k]
		inGroup := map[int]bool{}
		for _, p := range members {
			inGroup[p.PID] = true
		}
		var top []rawProc
		for _, p := range members {
			if !inGroup[p.PPID] {
				top = append(top, p)
			}
		}
		if len(top) == 0 {
			top = members
		}
		agent := top[0]
		for _, p := range top {
			if p.PID < agent.PID {
				agent = p
			}
		}
		if seen[agent.PID] {
			continue
		}
		seen[agent.PID] = true

		root := agent.PID
		var info *macLaunchInfo
		for _, anc := range ancestorPIDs(agent.PID, byPID) {
			if li, ok := infoByPID[anc]; ok {
				info, root = &li, anc
				break
			}
		}
		tty := normalizeTTY(agent.TTY)
		s := macSession{PID: root, AgentPID: agent.PID, PGID: agent.PGID, Tool: k.tool, TTY: tty, Alive: true,
			Source: "scan", command: agent.Command, Self: mine[agent.PID] || mine[root]}
		if in.live {
			s.startedEpoch = procStartEpoch(agent.PID)
			s.Started = epochISO(s.startedEpoch)
		}
		cmdName, cmdTask := titleAndTask(agent.Command)
		if info != nil {
			s.Task, s.Name, s.Source = info.Slug, info.Slug, "launch-info+scan"
		}
		s.Task = firstNonEmpty(s.Task, cmdTask)
		s.Name = firstNonEmpty(s.Name, cmdName)
		if pane, ok := in.panes[tty]; ok && tty != "" {
			s.TmuxTarget, s.tmuxSession = pane.Target, pane.SessionName
			s.Title = firstNonEmpty(pane.SessionName, pane.Title)
			s.Name = firstNonEmpty(s.Name, pane.SessionName)
		} else if tab, ok := in.tabs[tty]; ok && tty != "" {
			wid := tab.WindowID
			s.WindowID, s.Bounds = &wid, tab.Bounds
			s.Title = firstNonEmpty(tab.CustomTitle, tab.Title)
			s.Name = firstNonEmpty(s.Name, tab.CustomTitle)
		}
		if s.Bounds == nil && info != nil {
			s.Bounds = info.Bounds
		}
		if saved, ok := in.names[nameKey(agent.PID, s.startedEpoch)]; ok && saved.Name != "" {
			s.Name = saved.Name
		} else if saved, ok := in.names[nameKey(root, s.startedEpoch)]; ok && saved.Name != "" {
			s.Name = saved.Name
		}
		s.Kind = map[string]string{"tmux": "tmux", "terminal": "window", "tty": "tty"}[s.backend()]
		if in.live && !fast {
			s.Cwd = procCwd(agent.PID)
			if s.Tool == "codex" {
				s.Variant, s.Home = procCodexHome(agent.PID)
			}
			if tty != "" {
				s.State = inferScreenState(readSessionText(&s, false, 30), hasActiveWorkChildren(agent.PID, in.procs))
			}
		}
		sessions = append(sessions, s)
	}

	if includeAll {
		live := map[string]bool{}
		for _, s := range sessions {
			if s.Task != "" {
				live[s.Task] = true
			}
		}
		for _, li := range in.infos {
			if live[li.Slug] || (toolFilter != "" && li.Tool != "" && li.Tool != toolFilter) {
				continue
			}
			sessions = append(sessions, macSession{PID: li.PID, AgentPID: li.PID, Tool: firstNonEmpty(li.Tool, "unknown"),
				Kind: "tty", Bounds: li.Bounds, Name: li.Slug, Task: li.Slug, Source: "launch-info"})
		}
	}
	sort.SliceStable(sessions, func(i, j int) bool {
		if sessions[i].Alive != sessions[j].Alive {
			return sessions[i].Alive
		}
		return sessions[i].PID < sessions[j].PID
	})
	return sessions
}

// resolveSession turns a <ref> into one session: self, a PID / agent PID /
// Terminal window id, a tty, an exact name/task/title/tmux target, or a unique
// substring of those or of the command line.
func resolveSession(ref string, sessions []macSession) (*macSession, error) {
	needle := strings.TrimSpace(ref)
	if needle == "" {
		return nil, fmt.Errorf("session reference is required")
	}
	if needle == "self" {
		var hits []int
		for i := range sessions {
			if sessions[i].Self {
				hits = append(hits, i)
			}
		}
		if len(hits) == 1 {
			return &sessions[hits[0]], nil
		}
		return nil, fmt.Errorf("could not identify calling session as self")
	}
	if n, err := strconv.Atoi(needle); err == nil {
		for i := range sessions {
			s := &sessions[i]
			if s.PID == n || s.AgentPID == n || (s.WindowID != nil && *s.WindowID == n) {
				return s, nil
			}
		}
		return nil, fmt.Errorf("no live session with pid/window %d", n)
	}
	if strings.HasPrefix(needle, "tty") || strings.HasPrefix(needle, "/dev/tty") {
		tty := normalizeTTY(needle)
		for i := range sessions {
			if sessions[i].TTY == tty {
				return &sessions[i], nil
			}
		}
		return nil, fmt.Errorf("no live session on tty %s", tty)
	}
	low := strings.ToLower(needle)
	var exact, partial []int
	for i, s := range sessions {
		if !s.Alive {
			continue
		}
		for _, f := range []string{s.Task, s.Name, s.Title, s.TmuxTarget, s.tmuxSession} {
			if f != "" && strings.ToLower(f) == low {
				exact = append(exact, i)
				break
			}
		}
		for _, f := range []string{s.Task, s.Name, s.Title, s.TmuxTarget, s.command} {
			if strings.Contains(strings.ToLower(f), low) {
				partial = append(partial, i)
				break
			}
		}
	}
	if len(exact) == 1 {
		return &sessions[exact[0]], nil
	}
	if len(partial) == 1 {
		return &sessions[partial[0]], nil
	}
	if len(partial) > 1 {
		var desc []string
		for _, i := range partial {
			s := sessions[i]
			desc = append(desc, fmt.Sprintf("%d(%s:%s)", s.PID, s.Tool, firstNonEmpty(s.Name, s.Task, s.TTY)))
		}
		return nil, fmt.Errorf("ambiguous session ref '%s': matches %s", ref, strings.Join(desc, ", "))
	}
	return nil, fmt.Errorf("no live session matching '%s'", ref)
}

// ---- state heuristic -----------------------------------------------------------

var (
	busyLineRe   = regexp.MustCompile(`(?i)(?:[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏]|esc to interrupt|ctrl\+c to interrupt|\b(?:Thinking|Working|Running|Searching|Reading|Editing|Waiting for|Generating)\s*(?:\.\.\.|…|\(\d+s))`)
	idlePromptRe = regexp.MustCompile(`(?i)^\s*(?:[❯›>](?:\s*[❯›>])*\s*$|[❯›>]\s+Auto mode:|Type your message|Ask anything|Send a message|\?\s+for shortcuts)`)
)

// inferScreenState reads the last non-blank rows bottom-up, so an idle prompt
// at the bottom overrides an older spinner line scrolled above it.
func inferScreenState(lines []string, activeChildren bool) string {
	if activeChildren {
		return "busy"
	}
	var tail []string
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			tail = append(tail, l)
		}
	}
	if len(tail) > 4 {
		tail = tail[len(tail)-4:]
	}
	for i := len(tail) - 1; i >= 0; i-- {
		if busyLineRe.MatchString(tail[i]) {
			return "busy"
		}
		if idlePromptRe.MatchString(tail[i]) {
			return "idle"
		}
	}
	return "idle"
}
