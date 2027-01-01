# agents-cli

ListAgents / SendMessage verbs for every agent TUI on a Windows workstation:
Claude Code, Codex, agy (Gemini), Qwen, OpenCode, Copilot.

Claude Code's own mesh (`ListAgents`, `SendMessage`) only sees other Claude
sessions. Nothing else can join it, so this wraps the console instead: it finds
the windows that host an agent, reads their screens, and types into their input
buffers. Same contract as tasks-cli / oneshot-cli / mailkeep: a local Go binary,
JSON on stdout and nothing else, errors as JSON with a non-zero exit, no daemon,
no port, no MCP.

```
agents-cli ls    [--tool codex|agy|qwen|claude|opencode|copilot] [--all] [--fast]
agents-cli tail  <ref> [--lines N] [--above N]
agents-cli send  <ref> --stdin | "text" [--no-enter] [--via auto|inject|native] [--force]
agents-cli sends [--since 1d] [--limit 50]
agents-cli key   <ref> enter|escape|ctrl-c|ctrl-u|tab|up|down|backspace
agents-cli wait  <ref> [--idle-for 10s] [--timeout 10m] [--match REGEX]
agents-cli name  <ref> "label"
agents-cli adopt <pid> --tool T [--name L]
agents-cli stop  <ref> --confirm <pid>
agents-cli stops [--since 7d] [--scrub]
agents-cli version
```

## Stopped-window watcher

Copy the same executable to any Windows PC; the watcher needs no installer,
admin rights, scripts, task files, ringmaster, or provider credentials.

Choose **Settings → General → Help** for the included single-page guide, or run
`agents-cli help --open`. It covers the panel, shortcuts, parking, diagnostics,
send audit and CLI basics. The page works offline and is embedded in the EXE.

```
agents-cli watch start
agents-cli watch list
agents-cli watch stop
```

`start` detaches a low-priority watcher with a small nonactivating panel and a
tray icon. `run` keeps it attached to the command lifetime for debugging.
`--monitor N` chooses a physical monitor on launch; `watch monitors` lists them.
Settings in the panel remembers the monitor and individually enabled virtual
desktops. All desktops are monitored by default. Each session shows its desktop;
excluded desktops neither appear nor flash. Monitor and desktop choices are
separate. A disconnected monitor falls back to the primary screen.

Hide puts the panel in the tray. The tray tooltip shows the stopped count;
click it to reopen without taking focus. Stopped and unknown sessions on the
current desktop have individual rows with their desktop number; other desktops
have stopped, working and unknown counts. Click a desktop's summary to expand or
collapse its sessions inside the panel, without switching desktop or activating
a window. Expanded rows use the same style and desktop labels, with needs input
and stops ahead of working sessions. Click a session row to go to that window
on its desktop. Current-desktop work has a summary count.
Fixed groups are confirmed needs input, error, finished, working, then
idle/check or unavailable. Ambiguous idle can never outrank a confirmed input wait.
Rows keep their place within a group; a session moves only when its group changes,
joining the end of its new group. New sessions append within their group.
Click a session to bring its window forward. Click × to close its dedicated
console and end the session. Open Recents to recover a closed conversation.
Vibe uses its saved session ID and original working directory. Older entries
without a verified ID offer the provider's session browser where available.
The panel grows to fit the stopped rows within the
chosen monitor's work area; scroll when they exceed the available height.
After Hide, a new or changed stopped/unknown status on the current desktop can
reopen the panel without activation. Age ticks, background-desktop changes and
working counts do not reopen it.
Only an explicit session-row click or session shortcut activates another window.
Row clicks select the last fully painted row on mouse press. The panel holds
its position and painted rows until release, so a new input wait or a height
change cannot redirect the click. Closed/reused processes and changed window
owners/session targets are rejected instead of guessing. Caption differences are
logged, rather than assuming a title change means a different window; animated
title prefixes are ignored when comparing captions.

`%LOCALAPPDATA%\agents-cli\watch\clicks.jsonl` records each row action or rejection:
press/release position, painted label, PID/HWND, native title, process identity,
activation result and foreground immediately after the request. It keeps one
previous file; each file is limited to 256 KiB. These private diagnostics may
contain session names and window titles. An activation request is not proof the
desktop switch has completed; the live activation check remains an owner check.

Confirmed input waits have a filled strong amber band with dark text and a
bold NEEDS INPUT label. Errors are red, explicit completion is green, working
is plain neutral, and idle/check or unavailable states have a blue background.
Age appears only as a number;
no row or label fades. The earlier trial-colour/idle switches were removed so
their meanings cannot conflict. The existing theme.json palette remains editable;
legacy fade settings are ignored. Settings reloads the palette (restart for a
changed background).

An empty composer alone cannot reliably distinguish a completed answer from a
natural-language question, so ambiguous idle is labelled idle/check in blue.
Recognised input/approval prompts, Codex questions and explicit review handoffs
receive the amber highlight. These detections are heuristics.
An unchanged screen alone is not evidence of a hung model. Reader failure is
shown in red, and unknown screens have their own rows as well as a header count.

Each row shows sub-agent counts as `agents: 2/3 running`. Claude and Codex
counts use local child-session lifecycle records when the owning session can
be verified. Completed children remain in the total but not the running count.
Missing identities or ambiguous lifecycle records show unknown, not zero.
Only lifecycle metadata is read; transcript text is not saved in watcher state.
A positive running count keeps the session working even when its composer is
idle. Screen counts remain a fallback: Claude footer totals do not imply all
agents are running, and Codex background terminals are not sub-agents. Copilot
explicit agent summaries can be read when visible. The watcher never opens
these views or prompts a model. agy/Vibe counts are not currently exposed.

AGY state uses its live composer, progress footer and background-task strip.
A timestamped task marked `running` below the composer keeps the session
working even when the composer is empty. A task count alone is not proof of
running work, and background commands are not counted as sub-agents. Approval
menus and explicit final questions remain input waits; old transcript wording
does not determine the live state.
The watcher also checks a bounded set of live AGY descendant commands, guarded
by process creation times. Recognised shell/Python commands and noninteractive
Codex children keep an idle or blank-screen session working; persistent MCP/stdio
bridges are excluded. `work_processes` in status/tail is a process count, not a
sub-agent count. Internal AGY agents without a visible signal or recognised
child process remain unverifiable. Blank console reads receive one short retry;
stale screen text is never used as proof of activity. AGY is reread every two
seconds so a cached idle screen cannot hide newly started work.

The executable and tray use the embedded terminal-and-agents icon in
`cmd/agents-cli/agents.ico`; the checked-in Windows resource object lets normal
Go builds include it without additional build tools.

Numbered global shortcuts select the first ten displayed session rows in panel
order: Ctrl+Alt+Shift+1 through 9, then 0 for the tenth. Numbers appear at the
right of each row and follow the visible rows when scrolling or reordering.
Settings cycles between Ctrl+Alt+Shift (default), Ctrl+Alt, Ctrl+Shift, and Off;
the choice is remembered. A global registration conflict disables the entire
set and is shown in Settings. Application-local shortcut conflicts cannot be
detected, so select a different combination or Off if an application needs it.
Shortcuts work while the panel is hidden and pause while Settings is open.

Settings also has an independent **Next session** shortcut, defaulting to Ctrl+Win+Z. Choose
Ctrl+Win+Z, Ctrl+Alt+Shift+Z, Ctrl+Alt+Z, or Off. It activates whichever session
is first and unparked in the last displayed panel frame, including the scroll position;
it never pins a PID or task. If an agent is already foreground, it advances through
displayed idle or attention rows, wrapping around and skipping the active session
and parked sessions. **Settings → Navigation → Skip sessions with errors** is
enabled by default. Clear it to include error sessions in the rotation.
Search Settings for **quota** or **credits** from any category to find the checkbox.
With no other eligible row the shortcut does nothing.
The same session identity guards apply. Its
registration status is shown separately and a collision does not disable the
numbered shortcuts. Windows reserves Win-key combinations, so Ctrl+Win+Z is
offered only subject to successful registration, not as universally available.
An explicitly saved Off choice remains Off after an upgrade. Before using the
chord on another PC, check its registration in Settings or the `shortcuts`
section of `watch list`. With the shortcut Off or unavailable, the watcher does
not intercept it, and it may reach the foreground application.

Settings also offers separate **Park active** and **Rename active** shortcuts.
They start Off; Ctrl+Alt+Shift+P / R are the first choices, with Ctrl+Alt+P / R
alternatives, plus Ctrl+Win+P / R. Each registers independently and reports collisions. They target
the foreground agent, including an exact unique Terminal tab caption, and refuse
ambiguous tabs or unrelated apps. Park toggles parking; Rename opens the existing
editor. Global registration does not detect every application-local shortcut.

Right-click a session for **Park / Unpark**, **Shelve**, or **Rename…**.
Parking moves the row to the bottom and displays **PARKED** on dark grey;
Ctrl+Win+Z skips it. Status changes do not clear parking;
attention stays off until unparked. Parking lasts for the current watcher run; it does not
stop or suspend the agent. Explicit numbered shortcuts and row clicks still work.

**Shelve** saves resume details and closes the session immediately, interrupting active work.
Shelf survives watcher and Windows restarts. Search by name, agent or project,
then **Resume** to reopen the same conversation, account and working folder on
the current desktop without taking focus. Repeated Resume refuses
duplicates. No process is forcibly killed; failed verification or closing leaves
the window open and reports the problem. Shelving currently supports Claude and
Codex; other providers stay open. Continuing with a different agent is deferred.

```text
agents-cli shelf ui
agents-cli shelf list
agents-cli shelf list --all
agents-cli shelf clear ID
agents-cli shelf resume ENTRY_ID
agents-cli shelf cancel ENTRY_ID
agents-cli park self
agents-cli unpark self
agents-cli shelve self
```

`park` and `unpark` set the state explicitly; repeating them does not toggle it.
`shelve` requests shelving directly, just like the row menu. `self` uses the caller's
console identity or exact Codex thread ID, and refuses ambiguous matches.
An explicit PID or unique label can replace `self`. Add `--check` to resolve the
target without changing it or opening a dialog.

Shared **park**, **shelve** and **rename-session** skills live in `skills/`.
They are installed into each harness's skill directory; use its native skill
invocation or picker. `rename-session` uses a native saved-session rename only
when the harness receipt confirms support; otherwise it queues a window/tab and
watcher-row rename and reports that narrower scope.
OpenCode slash-command adapters are in `skills/opencode-commands/`.

Selecting a Windows Terminal session selects its tab before bringing the window
forward. The console title must match exactly one tab in that window. Duplicate
or overridden tab titles are refused; the reason is recorded in `clicks.jsonl`.

Settings independently controls **Blink selected window**, **Bring selected
window forward**, and **Allow selection to switch desktops**. Selection blinking
uses one temporary title-bar band matching the selected row's colour, with the
window title retained. Double-click a row for a bright white locator pulse.
The band leaves the icon
and window buttons uncovered. It only appears while the target has foreground
focus, and stops on another selection, focus loss, movement or minimisation.
Windows without verified caption/button bounds are left untouched. This works
without Windows 11-only caption colouring APIs. Hotkey activation waits for the chord to be
released. The bounded click log records shortcut receipt, release timeout,
cancellation and activation separately; it records no typed input.

To stop the background watcher, choose **Exit** from its tray right-click menu
or the panel header. This removes the panel and tray icon and releases its global
shortcuts; agent sessions keep running. **Hide** only hides the panel.

The watcher reuses the CLI's state classifier. Two matching stopped samples,
two seconds apart, suppress brief pauses and normally notify within about four
seconds. `--stable D` changes that threshold. Startup-idle sessions are listed
without flashing. Confirmed input/question/review transitions flash only that window's
taskbar button when its desktop is being viewed, until it is foreground.
Off-desktop stops remain in the panel information without taskbar flashing;
switching to their desktop starts their pending flashes. Switching away clears
their flashes, including flags left by older watcher builds. Unknown desktop
identity never starts a flash. Stops append one JSON line with name,
time and wait reason. Unknown/unreadable screens never count as completion;
`watch list` includes grouped `sessions` rows and coverage counts as well as the
separate `stopped` list, so unsupported states remain visible by name and desktop.

One persistent detached reader handles the consoles; it does not repeatedly
spawn `ls`. Console accessibility events invalidate idle-screen snapshots,
busy windows are sampled every two seconds, and a ten-second reread covers
missed events. Discovery refreshes every fifteen seconds. A four-second worker
watchdog bounds each discovery/read step rather than the combined scan of all
sessions. Completed rows stream progressively; a partial scan never removes
unread sessions or counts one console snapshot twice. A nine-second parent
heartbeat bounds an unresponsive reader, with scheduling slack for the normal
two-second pause. On restart, identities remain visible as status unavailable;
the reader begins after its last attempted console so a hung window cannot
repeatedly starve later sessions. Transient console read failures are unknown,
not evidence of an agent error or completion. `watch list` includes
`reader_restarts`, `reading_pid`, and `last_scan_ms` for diagnosing busy machines.
The header shows a reader error code. `watch list` also reports `error_code`,
`reader_stage`, the running watcher's `build_commit`, `last_reader_error` (code,
stage, PID when known, UTC time, detail and exit status when available),
`last_console_error` for individual unreadable targets, and
`reader_error_counts`. The last error and counts survive recovery for the current
watcher run. No console or conversation text is added to these diagnostics.
Individual console failures do not overwrite the last whole-reader failure.

| Code | Meaning |
| --- | --- |
| WR101 | Reader process could not be started or its pipe created. |
| WR102 | Parent received no reader heartbeat within its deadline. |
| WR103 | Reader returned invalid structured data. |
| WR104 | Reader exited with its watchdog status (step deadline exceeded). |
| WR105 | Reader exited unexpectedly; exit status is included when available. |
| WR106 | Reader output pipe could not be read, including oversized records. |
| WR107 | Process/session discovery failed. |
| WR108 | A specific console could not be read; other sessions can continue. |

`reader_stage` identifies startup, discovery, read or the normal pause between
scans. A timeout's PID is the last reported read target, not proof that the target
caused the timeout: scheduling delays or blocked reader output can also contribute.

Muted sessions are excluded before reading. Windows
Terminal message-only ConPTY handles cannot be flashed and are skipped; use
classic console windows for taskbar notification. Copilot uses the existing
footer/composer detector, including menus and permission waits.

Local status, settings and event log live in
`%LOCALAPPDATA%\agents-cli\watch`; `--state-dir DIR` overrides it. No screen text
is saved unless you opt in with `feed text on` (see Event feed). Session names can contain private information, so keep these files
local. Enable **Start with Windows** in Settings to start the background watcher
at sign-in. Disable it there to remove the per-user startup registration.

`agents-cli mute <ref>` persistently excludes that session from screen polling.
`ls` keeps its metadata row with `polling_muted: true` and `state: "muted"`,
without reading its console; `tail` and `wait` refuse until `unmute <ref>`.
An already-running `wait` checks for a mute before each further read. The mute
is bound to PID plus process start time, so it does not affect a reused PID.
Muting does not pause the agent or send it a message. Explicit `send`/`key`
commands remain available. Use a numeric PID or registered name to mute;
discovery does not read live titles to resolve references.
Explicit `send` and `key` operations are audited locally in
`%LOCALAPPDATA%\agents-cli\sends.jsonl`. Run `agents-cli sends --since 1d --limit 50`
to view recent events. Correlated request, resolved-target, dispatch, key and
result events identify the caller/parent PID, nearest identifiable caller agent,
target PID/agent PID/start/thread ID, delivery method, message byte count,
Enter/force flags and submission outcome. Caller session ID is included when
available for Claude. Names, titles, message bodies, hashes, command lines and
raw error text are not stored in this audit.

Attempts are recorded before delivery; if that cannot be recorded, the command
refuses without sending. A later result-log failure is reported as `audit_error`
in the receipt and must not be treated as a reason to resend. A hard timeout
records its result when possible; a dispatch without a result means delivery is
unknown. Inspect the session before retrying. `submitted` reports the existing
delivery verifier's result, not completion of the agent's task.

The audit uses a bounded cross-process lock and rotates at 4 MiB, keeping one
previous file (about 8 MiB total). This starts with the updated executable; it
cannot reconstruct older sends or capture other tools' native messaging/manual
typing. Watch-mode polling creates no send audit events.

For generic console sends (including Claude), an explicit `send` with Enter
performs bounded screen checks to verify delivery even when polling is muted.
It does not change the mute setting or emit the screen contents. An explicit console send checks for an existing draft before pasting, including
when polling is muted. Claude's grey suggested message is not a draft: a send
replaces it. Text someone typed still blocks the send.

### Event feed

The watcher appends one line to `events.jsonl` in its state directory each time
a session changes state, so other agents can react without reading screens:

```json
{"time":"2026-12-10T16:02:11.402Z","event":"stopped","pid":1183128,"name":"PROJ-17","ticket":"PROJ-17","tool":"claude","state":"idle","phase":"finished","waiting_on":"idle / check","owner":true}
```

`event` is `stopped` (finished, asking a question or waiting at a prompt),
`working` (a stopped session started again) or `ended` (its process went away).
Parked sessions are included. `ticket` is taken from the launch-info task slug
or the session name. `owner` is true when one of the last visible lines contains
`OWNER:`, the convention for an agent that needs its owner. Lines written before
the `event` field existed are read as `stopped`.

```
agents-cli feed --since 1h                         # recent transitions (JSON)
agents-cli feed --follow --event stopped           # stream, one JSON line each
agents-cli feed wait --session PROJ-17 --event stopped --timeout 30m
```

Filters work with every form: `--session REF` (a PID, or part of the name or
ticket), `--except REF[,REF]` (`self` is the calling session), `--event`
(comma-separated) and `--match REGEX` against the raw JSON line. `feed wait`
exits with `reason: matched`, the `events` and a `cursor`, or `reason: timeout`
and a `cursor`. `follow` and `wait` see only lines written after they start,
unless `wait --after CURSOR` asks it to replay what was logged since an earlier
wait. No model is involved anywhere. The log rotates at 4 MiB, keeping one
previous file.

`ask` is true when the agent's final lines contain a question. `--ask` keeps
only stops that need the owner: a question, the `OWNER:` marker, an input
prompt (`state: prompt`) or an error such as a usage limit. `feed asks` lists
the live sessions whose newest event is such a stop; a session drops off once
it starts working again or ends. Both are plain text tests, with no model.

An agent that waits in a loop pays for every wake, so keep wakes rare:

```
agents-cli feed wait --ask --except self --batch 5m --timeout 8h --after CURSOR
```

`--batch 5m` keeps gathering for five minutes after the first match and
returns the newest event per session, so a burst of stops costs one wake.
With `--ask` the result also carries `waiting`: older asks still unanswered,
so each wake holds the whole list. `--except self` stops the waiter waking on
its own turns. Passing the returned `cursor` to the next wait's `--after` loses
nothing written in between.

Events carry metadata only. `agents-cli feed text on` also stores the last three
cleaned screen lines in each `stopped` event as `last`. It takes effect at the
next watcher start; `feed text off` stops it.

`ls` and `tail` are passive local console reads: they do not prompt the target
model. Model tokens are spent only if a coordinator interprets their output.
`ls --fast` skips all screen reads when only process metadata is needed.

`<ref>` is a pid (the window's root cmd.exe or the agent process inside it), a
launcher task slug, a label given with `name`, or a unique substring of the
name or window title. An ambiguous ref errors and lists the candidates.

## Give your LLM access

Install the Windows executable into a directory on PATH, such as `C:\Tools`,
then check `agents-cli version` from the agent's own shell. The agent needs
permission to execute local commands and access the target Windows console.
The existing agent sessions keep their own provider sign-ins; agents-cli needs
no model API key or MCP server registration.

Copy [the agent instructions](docs/agent-instructions.md) into the instruction
file your CLI loads. Merge them with existing instructions rather than
overwriting your rules. For use across projects, the usual user-level locations
are:

| Agent | User-level instruction file |
|---|---|
| [Claude Code](https://code.claude.com/docs/en/memory) | `~/.claude/CLAUDE.md` |
| [Codex](https://developers.openai.com/codex/guides/agents-md) | `~/.codex/AGENTS.md` (or `$CODEX_HOME/AGENTS.md`) |
| [GitHub Copilot CLI](https://docs.github.com/en/copilot/how-tos/copilot-cli/customize-copilot/add-custom-instructions) | `~/.copilot/copilot-instructions.md` |
| [OpenCode](https://docs.opencode.ai/docs/rules/) | `~/.config/opencode/AGENTS.md` |
| [Mistral Vibe](https://docs.mistral.ai/vibe/code/cli/agents) | `~/.vibe/AGENTS.md` (or `$VIBE_HOME/AGENTS.md`) |

Here `~` means the Windows user's home directory. Alternatively, put the
instructions in the CLI's project-level instruction file to limit their scope.
Restart the agent session after changing its global instructions. These files
teach the model how to invoke the CLI; command approvals still belong to the
agent's own permission system.

For a read-only setup check, ask the agent:

> Run `agents-cli version`, then `agents-cli ls --fast`, and summarize the
> sessions found. Do not send messages, launch agents or stop anything.

This verifies the executable and shell access without prompting other models.
Mempalace and other MCP tools are separate integrations; agents-cli works
without them.

## How sessions are found

`ls` unions three sources and folds them onto the console-owning root process:

1. **Process scan.** Every process classified as an agent (`claude.exe`,
   `codex.exe`, `agy.exe`, `node.exe` running `@qwen-code`, `@github\copilot`,
   `opencode-ai`, `@openai\codex` or `@google/gemini-cli`) is walked up through
   cmd/bash/powershell/node parents to the top-most shell. One row per root; if a
   root hosts several agents (a Claude session running `codex exec` in its Bash
   tool), the shallowest one is the window's own TUI. Claude's daemon and
   `--bg-pty-host` processes are infrastructure and skipped; sessions under a
   pty-host are reported with `kind: "bg"`.
2. **launch-info.** `%USERPROFILE%\tasks\in-progress\*.launch-info.json`, written
   by the task launcher, supplies task slug, zone, session and thread ids. Dead
   pids show with `alive: false` only under `--all`.
3. **Adopted.** `%APPDATA%\agents-cli\sessions.json`, written by `adopt` and
   `name`, keyed by pid with the process start time so a reused pid is ignored.

Without `--fast`, `ls` also peeks each live session for its window title and a
`state` guess: `busy` (spinner, "esc to interrupt"), `prompt` (a y/n or
permission question is on screen), `idle` (bare input prompt), else `unknown`.

## How the console is reached

A process can be attached to only one console at a time, and the caller's own
stdout may *be* a console. So every console operation runs in a hidden,
detached child copy of this binary (`agents-cli _attach ...`) which calls
`FreeConsole` + `AttachConsole(pid)`, does the work, and writes JSON back over a
pipe:

- **peek** opens `CONOUT$` (the *active* buffer, so alternate-screen TUIs are
  captured) and reads the visible window rows with `ReadConsoleOutputCharacterW`.
  Read-only.
- **inject** opens `CONIN$` and writes key events with `WriteConsoleInputW`.
  The text goes in one burst and Enter in a separate write after a length-scaled
  pause (500 ms to 4 seconds for nonempty text):
  TUIs treat a fast burst as a paste and turn a trailing CR into a newline
  instead of a submit.
  `send` then checks for submission and may retry Enter once, only when a fresh
  screen still shows the draft or paste pill. Claude's `[Pasted text ...]` and
  Codex's `[Pasted Content ...]` both count as unsubmitted input. A receipt with
  `submitted: false` means delivery could not be confirmed; inspect the target
  before retrying. `--no-enter` only types and never retries or verifies.
- **key** writes a single named virtual key (never a burst), so editing keys
  like `ctrl-u` are interpreted, not pasted.

`send --via auto --allow-argv` uses Codex's queue only for an identified running executable
and profile with a thread id, without `--no-daemon`. Codex explicitly rejects
queuing to a standalone `--no-daemon` TUI; those rows report `can_native: false`
and `native_unavailable`, and auto uses injection. Explicit native sends fail
before invoking Codex when unavailable. Queue failures never silently fall back
to injection, which could duplicate a message.

Native sends run the target's exact executable with its own `CODEX_HOME`,
including the default `.codex` home when the caller uses `.codex-second`.
To label Codex profiles in the watcher and the JSON `variant` field, create
`%APPDATA%\agents-cli\codex-profiles.json` with absolute profile paths as keys,
for example `{"C:/Users/me/.codex-work":"work"}`. Unlisted profiles display
as `codex`, and all profiles use `codex` for tool filtering. `--no-enter` always uses
injection in auto mode; explicit native plus `--no-enter` is rejected.
Queue calls are bounded to 20 seconds; a timeout does not prove non-delivery.
Without `--allow-argv`, auto uses console injection. Explicit native sends
require this opt-in because Codex queue accepts the message only as an argument.

`tail --lines N` returns the last N rows after trimming trailing blank rows;
without it, the full visible screen is retained. Put `--` before literal message
text that begins with flags. Duplicate exact labels are ambiguous, and launcher
metadata with a mismatched process start time is ignored to protect against PID
reuse.

`wait` reports screen stability, not proof that a model completed. `--match`
searches the whole visible screen including echoed prompts; choose an answer
that is absent from the prompt. State is a heuristic: background Claude and
some OpenCode screens legitimately remain `unknown`.

## Copilot CLI

Copilot is discovered from `copilot.exe` or the npm `@github/copilot` loader
(Windows or forward-slash paths). The loader and native child fold into one
session; either the root cmd PID or native Copilot PID resolves. Detection does
not depend on the window title: the live cmd.exe test window retained the title
`Windows PowerShell` after Copilot initialized its shell support.

Copilot's footer says `Working esc interrupt`, without the `to` used by other
agents. `ls` and `tail` inspect that footer and the bordered composer, ignoring
old transcript text. An empty composer is `idle`, a draft or selection dialog
is `prompt`, and the interrupt footer is `busy`. `wait` requires an idle
composer as well as a stable screen; a stationary busy indicator or model
picker does not count as idle.

`send` uses bracketed paste, including multiline/Unicode text, then waits for
the composer to settle before sending a separate Enter. This also prevents
slash-command completion from consuming text midway through a paste. The
initial delay scales with length (800 ms plus 100 ms per 200 characters, capped
at 4 seconds), followed by bounded screen checks. `submitted: true` means an
empty composer or a newly opened dialog was observed, not that the model has
finished. After Enter, `send` verifies the pane and, while the composer still
shows the draft at a live prompt with no dialog open, retries Enter with
backoff (up to 3 retries) instead of leaving the text unsubmitted. Busy and
menu screens are never retried: a second Enter could select a model or approve
a tool. If `submitted` is false or a console check fails, inspect `tail`
before retrying. `--no-enter` only pastes and returns `submitted: false`.
Muted sessions skip post-paste screen checks and cannot confirm submission. For unmuted
sessions, sending while busy or in a menu is refused; use `wait` or `key` first.

`key enter`, `escape`, `up` and `down` use ordinary Win32 key events. Enter uses
the same record shape as send's submission, and arrows navigate the model
picker. No Copilot-specific VT-key workaround is needed. `stop` retains the
usual exact root-PID `--confirm` requirement.

Authentication uses `copilot login` or interactive `/login` (OAuth, with
browser/device-code flows). Supported environment tokens take precedence in
the order `COPILOT_GITHUB_TOKEN`, `GH_TOKEN`, `GITHUB_TOKEN`; fine-grained PATs
need the Copilot Requests permission, and classic PATs are unsupported. See
[GitHub's authentication guide](https://docs.github.com/en/copilot/how-tos/copilot-cli/set-up-copilot-cli/authenticate-copilot-cli).
The tested CLI has no standalone subscription-status command. `/usage` shows
session usage; a successful trivial `copilot -p` prompt verifies usable model
access, not the billing plan or renewal status. Organization policy can also
block access; see [GitHub's auth troubleshooting guide](https://docs.github.com/en/copilot/how-tos/copilot-cli/set-up-copilot-cli/troubleshoot-copilot-cli-auth).
If login is needed, the user completes it; agents-cli does not handle credentials.

Live verification on 2026-10-16: `copilot --version` reported 1.0.83 and a trivial
prompt succeeded. The single cmd.exe session launched with `--no-auto-update`
displayed 1.0.74 from the npm-bundled native executable. Version output and the
interactive banner differed on this installation; compare both when reporting
issues. The repo build was tested against that session with short, long,
multiline and Unicode prompts, the four named keys, menu/busy/idle states,
`wait`, and confirmed stop. Fake-console tests run with `go test ./...`.

## Safety

- `send` refuses when the target is a Claude session **and** the caller is a
  Claude session, unless `--force`. Claude-to-Claude should use the native
  `SendMessage`; two channels into one TUI interleave text.
- `stop` resolves to exactly one pid, prints what it would kill, and does nothing
  without `--confirm <that pid>`. It refuses the caller's own tree. It kills by
  pid only (root plus descendants), never by image name.
- Stop auditing is local only. `%LOCALAPPDATA%\agents-cli\stops.jsonl` retains
  `ts, pid, tool, source, killed, failed, caller_pid, result`. It omits labels,
  titles and caller command lines, strips these fields from older entries and
  removes entries older than 30 days whenever a stop is logged. `agents-cli
  stops --scrub` applies that cleanup immediately. Updates use a process lock
  and a temporary file so concurrent stops preserve each other's records.

## Privacy

Use `agents-cli send <ref> --stdin` and supply the message through the caller's
stdin pipe (or redirect an existing protected file). Positional message text
remains supported, but appears in the original process command line and may be
captured by shell history or the calling agent. Do not construct a shell command
containing a credential, including an `echo` pipeline. For real credentials use
the workstation's secret-cli workflow instead of sending them to an agent.

Console helpers receive prompt text through stdin, not process arguments. Send
receipts contain delivery metadata, never the message or raw native CLI output.
Malformed helper output is not echoed in errors. Codex native queue requires
`--allow-argv`; its external CLI cannot currently accept the prompt privately.

`tail` and `wait` deliberately return the target screen, which may contain
sensitive material. So does the event feed's `last` field after `feed text on`;
it stays off by default. `ls` returns session metadata. These outputs are not
automatically redacted: review where you send or retain them. A receiving AI
provider may store prompts and screen output under its own policies.

## Install

```
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\install.ps1
```

Uses the installed Go toolchain and cached modules only (no downloads), runs
the tests, builds with the commit stamped in, and swaps the binary into
`C:\Tools\agents-cli.exe`. `agents-cli version` reports the commit.

Config is environment-only: `AGENTS_CLI_TASKS_DIR` overrides the launch-info
directory.

## macOS

The same source builds a macOS binary that drives agents running in
Terminal.app tabs (via AppleScript) or tmux panes:

```
go build -o ~/.local/bin/agents-cli ./cmd/agents-cli
```

It supports `ls`, `tail`, `send`, `key`, `wait`, `name`, `stop`, `stops`,
`sends` and `version`. The watch panel, shelf, feed, park, mute and adopt
commands are Windows-only. `send` types the text, waits for the screen to
echo it, then presses Enter separately. `stop` previews unless given
`--confirm <pid>`, and `--close-window` closes a single-tab Terminal window
afterwards. Terminal.app appends Return to every scripted input, so there
`key` accepts only `enter`, and `send --no-enter` is refused; run the agent
in tmux for other keys. The first Terminal.app call asks for Automation
permission. Logs and labels are kept in `~/.local/state/agents-cli`
(`AGENTS_CLI_STATE_DIR`), and `AGENTS_CLI_TMUX` selects the tmux binary.

## Not in scope

Cross-machine sessions (that is `csf`, which talks to the Mac gateway), a TUI,
byte-exact PTY mirroring (peek is a screen snapshot; spinners are approximate),
OpenCode's ACP server and Qwen's shared board (both candidates for a later
`--via native`).
