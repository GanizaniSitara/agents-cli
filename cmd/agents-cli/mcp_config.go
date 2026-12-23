package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type mcpServerSpec struct {
	stem  string
	shell bool
	args  []string
}

func normalizeCommandText(s string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), `\`, "/"))
}

func firstCommandToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if s[0] == '"' || s[0] == '\'' {
		quote := s[0]
		if end := strings.IndexByte(s[1:], quote); end >= 0 {
			return s[1 : end+1]
		}
	}
	if end := strings.IndexAny(s, " \t"); end >= 0 {
		return s[:end]
	}
	return s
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
	if procName == "" {
		procName = firstCommandToken(rawCmd)
	}
	pStem := commandStem(procName)
	// Windows .cmd/.bat shims spawn via cmd.exe; Unix shebang CLIs such as npx spawn via node/python.
	shimHost := pStem == "cmd" || pStem == "node" || pStem == "python" || pStem == "python3"
	if pStem != spec.stem && (spec.shell || !shimHost || !containsCommandStem(cmd, spec.stem)) {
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
		shell := stem == "cmd" || stem == "pwsh" || stem == "powershell" || stem == "bash" || stem == "sh" || stem == "zsh"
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

func mcpConfigPaths(home, tool string) []string {
	var paths []string
	addGemini := func() {
		paths = append(paths,
			filepath.Join(home, ".gemini", "config", "mcp_config.json"),
			filepath.Join(home, ".gemini", "antigravity", "mcp_config.json"),
			filepath.Join(home, ".gemini", "settings.json"),
		)
		if plugins, _ := filepath.Glob(filepath.Join(home, ".gemini", "config", "plugins", "*", "mcp_config.json")); len(plugins) > 0 {
			paths = append(paths, plugins...)
		}
	}
	addCopilot := func() {
		paths = append(paths,
			filepath.Join(home, ".copilot", "mcp-config.json"),
			filepath.Join(home, ".copilot", "mcp_config.json"),
		)
	}
	switch tool {
	case "agy", "gemini":
		addGemini()
	case "copilot":
		addCopilot()
	case "":
		addGemini()
		addCopilot()
	}
	return paths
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

	var specs []mcpServerSpec
	for _, p := range mcpConfigPaths(home, tool) {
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
