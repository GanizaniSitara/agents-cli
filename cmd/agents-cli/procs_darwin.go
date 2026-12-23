package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// rawProc is one row of `ps -axo pid,ppid,pgid,stat,pcpu,tty,command`.
type rawProc struct {
	PID, PPID, PGID int
	Stat, TTY       string
	Command         string
	PCPU            float64
}

// Child processes that stay resident while an agent is idle: MCP servers,
// language servers, bridges and helper daemons are not evidence of work.
var idleChildMarkers = []string{
	"mcp", "stdio-bridge", "language_server", "language-server", "app-server",
	"chrome-native-host", "caffeinate",
}

// Executables whose presence under an agent means a tool call is running.
var activeWorkExes = map[string]bool{
	"xcodebuild": true, "swift": true, "swiftc": true, "clang": true, "cargo": true,
	"rustc": true, "go": true, "pytest": true, "git": true, "gh": true, "curl": true,
	"ssh": true, "scp": true, "rsync": true, "make": true, "cmake": true, "npm": true,
	"pnpm": true, "yarn": true, "brew": true, "docker": true, "kubectl": true,
	"tar": true, "zip": true, "unzip": true,
}

// runTool runs a helper binary with a hard timeout and returns its stdout.
func runTool(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 250 * time.Millisecond
	out, err := cmd.Output()
	return string(out), err
}

func normalizeTTY(tty string) string {
	tty = strings.TrimSpace(tty)
	if tty == "" || tty == "?" || tty == "??" {
		return ""
	}
	if strings.HasPrefix(tty, "/dev/") {
		return tty
	}
	return "/dev/" + tty
}

func parsePS(out string) []rawProc {
	var procs []rawProc
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 7 {
			continue
		}
		pid, e1 := strconv.Atoi(f[0])
		ppid, e2 := strconv.Atoi(f[1])
		pgid, e3 := strconv.Atoi(f[2])
		if e1 != nil || e2 != nil || e3 != nil || strings.Contains(f[3], "Z") {
			continue
		}
		pcpu, _ := strconv.ParseFloat(f[4], 64)
		// Rejoin the command from the original line so its spacing survives.
		rest := line
		for i := 0; i < 6; i++ {
			rest = strings.TrimLeft(rest, " \t")
			rest = rest[strings.IndexAny(rest+" ", " \t"):]
		}
		procs = append(procs, rawProc{PID: pid, PPID: ppid, PGID: pgid, Stat: f[3], PCPU: pcpu, TTY: f[5], Command: strings.TrimSpace(rest)})
	}
	return procs
}

func snapshotProcs() []rawProc {
	out, err := runTool(5*time.Second, "/bin/ps", "-axo", "pid=,ppid=,pgid=,stat=,pcpu=,tty=,command=")
	if err != nil {
		return nil
	}
	return parsePS(out)
}

// procStartEpoch is the process start time in whole seconds, 0 if unknown.
// Together with the PID it identifies one process generation.
func procStartEpoch(pid int) int64 {
	if pid <= 0 {
		return 0
	}
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || k.Proc.P_pid != int32(pid) {
		return 0
	}
	return k.Proc.P_starttime.Sec
}

func epochISO(epoch int64) string {
	if epoch == 0 {
		return ""
	}
	return time.Unix(epoch, 0).UTC().Format(time.RFC3339)
}

func procCwd(pid int) string {
	out, _ := runTool(2*time.Second, "/usr/sbin/lsof", "-a", "-d", "cwd", "-p", strconv.Itoa(pid), "-Fn")
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "n") {
			return strings.TrimSpace(line[1:])
		}
	}
	return ""
}

var codexHomeRe = regexp.MustCompile(`\bCODEX_HOME=(\S+)`)

// procCodexHome reads CODEX_HOME from the process environment. The variant
// label comes from codex-profiles.json ({"/path/to/home": "label"}) in the
// state directory, defaulting to "codex".
func procCodexHome(pid int) (variant, home string) {
	out, _ := runTool(2*time.Second, "/bin/ps", "eww", "-o", "command=", "-p", strconv.Itoa(pid))
	m := codexHomeRe.FindStringSubmatch(out)
	if m == nil {
		return "", ""
	}
	home = m[1]
	variant = "codex"
	if label := readCodexProfiles()[filepath.Clean(home)]; label != "" {
		variant = label
	}
	return variant, home
}

func pidExists(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func ancestorPIDs(pid int, byPID map[int]rawProc) []int {
	var chain []int
	seen := map[int]bool{}
	for cur := pid; cur > 1 && !seen[cur]; {
		seen[cur] = true
		chain = append(chain, cur)
		p, ok := byPID[cur]
		if !ok {
			break
		}
		cur = p.PPID
	}
	return chain
}

// descendantPIDs returns root and every process below it.
func descendantPIDs(root int, procs []rawProc) []int {
	children := map[int][]int{}
	for _, p := range procs {
		children[p.PPID] = append(children[p.PPID], p.PID)
	}
	var out []int
	stack := []int{root}
	seen := map[int]bool{}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		out = append(out, cur)
		stack = append(stack, children[cur]...)
	}
	return out
}

// hasActiveWorkChildren reports a running tool call under the agent: a known
// build/network executable, or any non-resident child that is running or busy.
func hasActiveWorkChildren(agentPID int, procs []rawProc) bool {
	byPID := map[int]rawProc{}
	for _, p := range procs {
		byPID[p.PID] = p
	}
	specs := configuredMCPServers(detectTool(byPID[agentPID].Command))
	for _, pid := range descendantPIDs(agentPID, procs) {
		p, ok := byPID[pid]
		if pid == agentPID || !ok {
			continue
		}
		top := p
		for cur, hops := p, 0; cur.PID != agentPID && hops < 32; hops++ {
			top = cur
			parent, exists := byPID[cur.PPID]
			if !exists {
				break
			}
			cur = parent
		}
		resident := false
		if top.PPID == agentPID {
			for _, spec := range specs {
				if spec.matches("", top.Command) {
					resident = true
					break
				}
			}
		}
		lower := strings.ToLower(p.Command)
		for _, m := range idleChildMarkers {
			if strings.Contains(lower, m) {
				resident = true
				break
			}
		}
		if resident {
			continue
		}
		if f := strings.Fields(p.Command); len(f) > 0 && activeWorkExes[strings.ToLower(filepath.Base(f[0]))] {
			return true
		}
		if strings.Contains(p.Stat, "R") || p.PCPU >= 5.0 {
			return true
		}
	}
	return false
}

func homeDir() string {
	home, _ := os.UserHomeDir()
	return home
}
