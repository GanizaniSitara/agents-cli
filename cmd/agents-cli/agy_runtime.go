package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// A live child command is independent evidence when AGY or Copilot leaves an idle
// composer or its console redraw is empty. Persistent MCP servers are excluded.
// Never use AGY's own CPU usage, file mtimes or old transcript text as liveness.
func agyWorkCommand(p *proc) bool {
	cmd := normalizeCommandText(p.Cmd)
	if cmd == "" {
		return false
	}
	switch p.Name {
	case "pwsh.exe", "powershell.exe":
		return hasCommandFlag(cmd, "-command") || hasCommandFlag(cmd, "-file") || hasCommandFlag(cmd, "-c") || hasCommandFlag(cmd, "-encodedcommand")
	case "cmd.exe":
		return hasCommandFlag(cmd, "/c")
	case "bash.exe", "sh.exe":
		return hasCommandFlag(cmd, "-c") || hasCommandFlag(cmd, "-lc")
	case "python.exe", "pythonw.exe":
		return strings.Contains(cmd, ".py") || hasCommandFlag(cmd, "-c")
	case "codex.exe":
		return hasCommandFlag(cmd, "exec")
	case "go.exe", "cargo.exe":
		return hasCommandFlag(cmd, "build") || hasCommandFlag(cmd, "test") || hasCommandFlag(cmd, "run") || hasCommandFlag(cmd, "check")
	case "dotnet.exe":
		return hasCommandFlag(cmd, "build") || hasCommandFlag(cmd, "test") || hasCommandFlag(cmd, "publish") || hasCommandFlag(cmd, "restore")
	case "msbuild.exe", "ninja.exe":
		return true
	case "cmake.exe":
		return hasCommandFlag(cmd, "--build")
	}
	return false
}

func normalizeCommandText(s string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), `\`, "/"))
}

func isInlineShellEval(p *proc, rawCmd string) bool {
	cmd := normalizeCommandText(rawCmd)
	switch p.Name {
	case "pwsh.exe", "powershell.exe":
		return hasCommandFlag(cmd, "-command") || hasCommandFlag(cmd, "-c") || hasCommandFlag(cmd, "-encodedcommand")
	case "bash.exe", "sh.exe":
		return hasCommandFlag(cmd, "-c") || hasCommandFlag(cmd, "-lc")
	}
	return false
}

func agentInfrastructureCommand(cmd string) bool {
	cmd = strings.ToLower(cmd)
	return strings.Contains(cmd, "mcp") || strings.Contains(cmd, "--stdio") || strings.Contains(cmd, "stdio-bridge")
}

type mcpServerSpec struct {
	stem  string
	shell bool
	args  []string
}

func commandStem(raw string) string {
	s := strings.Trim(normalizeCommandText(raw), `"'`)
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		s = s[idx+1:]
	}
	for _, ext := range []string{".exe", ".cmd", ".bat", ".com"} {
		if strings.HasSuffix(s, ext) {
			return strings.TrimSuffix(s, ext)
		}
	}
	return s
}

func containsCommandStem(cmd, stem string) bool {
	if stem == "" {
		return false
	}
	for offset := 0; offset < len(cmd); {
		idx := strings.Index(cmd[offset:], stem)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		offset = pos + len(stem)
		if pos > 0 {
			prev := cmd[pos-1]
			if prev != '/' && prev != ' ' && prev != '\t' && prev != '"' && prev != '\'' {
				continue
			}
		}
		rest := cmd[pos+len(stem):]
		for _, ext := range []string{".cmd", ".bat", ".exe", ".com"} {
			if strings.HasPrefix(rest, ext) {
				rest = rest[len(ext):]
				break
			}
		}
		if rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '"' || rest[0] == '\'' {
			return true
		}
	}
	return false
}

func (spec mcpServerSpec) matches(procName, rawCmd string) bool {
	cmd := normalizeCommandText(rawCmd)
	if cmd == "" || spec.stem == "" {
		return false
	}
	pStem := commandStem(procName)
	// On Windows, .cmd/.bat shims such as npx.cmd spawn as cmd.exe /c ""...\npx.cmd" ...".
	if pStem != spec.stem && (spec.shell || pStem != "cmd" || !containsCommandStem(cmd, spec.stem)) {
		return false
	}
	for _, arg := range spec.args {
		if !strings.Contains(cmd, arg) {
			return false
		}
	}
	return true
}

func parseMCPConfigSpecs(data []byte) []mcpServerSpec {
	var cfg struct {
		MCPServers map[string]struct {
			Command   string   `json:"command"`
			Args      []string `json:"args"`
			URL       string   `json:"url"`
			ServerURL string   `json:"serverUrl"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal(data, &cfg) != nil {
		return nil
	}
	var specs []mcpServerSpec
	for _, entry := range cfg.MCPServers {
		if strings.TrimSpace(entry.Command) == "" || entry.URL != "" || entry.ServerURL != "" {
			continue
		}
		stem := commandStem(entry.Command)
		shell := stem == "cmd" || stem == "pwsh" || stem == "powershell" || stem == "bash" || stem == "sh"
		var args []string
		for _, arg := range entry.Args {
			norm := strings.Trim(normalizeCommandText(arg), `"'`)
			if norm != "" {
				args = append(args, norm)
			}
		}
		if stem == "" || (shell && len(args) == 0) {
			continue
		}
		specs = append(specs, mcpServerSpec{stem: stem, shell: shell, args: args})
	}
	return specs
}

var mcpConfigCache struct {
	mu      sync.Mutex
	entries map[string]struct {
		at    time.Time
		specs []mcpServerSpec
	}
}

func configuredMCPServers(tool string) []mcpServerSpec {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	key := tool + "\x00" + home
	now := time.Now()
	mcpConfigCache.mu.Lock()
	if cached, ok := mcpConfigCache.entries[key]; ok && now.Sub(cached.at) < 5*time.Second {
		mcpConfigCache.mu.Unlock()
		return cached.specs
	}
	mcpConfigCache.mu.Unlock()

	var paths []string
	switch tool {
	case "agy":
		paths = []string{
			filepath.Join(home, ".gemini", "config", "mcp_config.json"),
			filepath.Join(home, ".gemini", "antigravity", "mcp_config.json"),
			filepath.Join(home, ".gemini", "settings.json"),
		}
		if plugins, _ := filepath.Glob(filepath.Join(home, ".gemini", "config", "plugins", "*", "mcp_config.json")); len(plugins) > 0 {
			paths = append(paths, plugins...)
		}
	case "copilot":
		paths = []string{
			filepath.Join(home, ".copilot", "mcp-config.json"),
			filepath.Join(home, ".copilot", "mcp_config.json"),
		}
	}
	var specs []mcpServerSpec
	for _, p := range paths {
		if data, err := os.ReadFile(p); err == nil {
			specs = append(specs, parseMCPConfigSpecs(data)...)
		}
	}
	mcpConfigCache.mu.Lock()
	if mcpConfigCache.entries == nil {
		mcpConfigCache.entries = make(map[string]struct {
			at    time.Time
			specs []mcpServerSpec
		})
	}
	mcpConfigCache.entries[key] = struct {
		at    time.Time
		specs []mcpServerSpec
	}{at: now, specs: specs}
	mcpConfigCache.mu.Unlock()
	return specs
}

func isAgentInfrastructureRoot(p *proc, rawCmd string, specs []mcpServerSpec) bool {
	for _, spec := range specs {
		if spec.matches(p.Name, rawCmd) {
			return true
		}
	}
	if isInlineShellEval(p, rawCmd) {
		return false
	}
	return agentInfrastructureCommand(rawCmd)
}

func agentRuntimeWork(s Session, processes procMap, command func(uint32) string, started func(uint32) time.Time) int {
	if (s.Tool != "agy" && s.Tool != "copilot") || s.AgentPID == 0 || processes[s.AgentPID] == nil {
		return 0
	}
	agent := *processes[s.AgentPID]
	agent.Cmd = strings.ToLower(command(s.AgentPID))
	if classify(&agent) != s.Tool {
		return 0
	}
	rootTime := started(s.PID)
	if rootTime.IsZero() || rootTime.Format(time.RFC3339) != normalizeWatchStart(s.Started) {
		return 0
	}
	agentTime := started(s.AgentPID)
	if agentTime.Before(rootTime) {
		return 0
	}
	specs := configuredMCPServers(s.Tool)
	work := 0
	commands := map[uint32]string{}
	readCommand := func(pid uint32) string {
		if value, ok := commands[pid]; ok {
			return value
		}
		value := command(pid)
		commands[pid] = value
		return value
	}
	children := processes.descendants(s.AgentPID)
	if len(children) > 32 {
		children = children[:32]
	}
	for _, pid := range children {
		p := processes[pid]
		if p.Name == "conhost.exe" {
			continue
		}
		childTime := started(pid)
		parentTime := started(p.PPID)
		if childTime.IsZero() || parentTime.IsZero() || childTime.Before(agentTime) || childTime.Before(parentTime) {
			continue // stale/reused parent IDs do not prove ownership
		}
		// Walk up to the direct child of AgentPID. If that direct child (or any
		// non-shell ancestor below it) is an MCP/infrastructure process, exclude
		// its entire subtree without suppressing real shell tool calls.
		top := p
		infrastructure := false
		for cur, hops := p, 0; cur != nil && cur.PID != s.AgentPID && hops < 32; cur, hops = processes[cur.PPID], hops+1 {
			top = cur
		}
		if top.PPID == s.AgentPID && isAgentInfrastructureRoot(top, readCommand(top.PID), specs) {
			infrastructure = true
		}
		if infrastructure {
			continue
		}
		copy := *p
		copy.Cmd = readCommand(pid)
		if agyWorkCommand(&copy) {
			work++
		}
	}
	return work
}

func agyRuntimeState(state string, work int) string {
	if work > 0 && (state == "idle" || state == "unknown") {
		return "busy"
	}
	return state // an explicit approval/question still needs the owner
}
