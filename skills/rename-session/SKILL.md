---
name: rename-session
description: Rename the current agent session through agents-cli when the user explicitly asks to rename this session, says "rename itself", or supplies a new session title. Uses native saved-session rename where supported and window/title-only fallback otherwise.
user-invocable: true
---

When the user explicitly asks to rename the current session, run `agents-cli rename self "NAME"` with the requested title. Preserve the title verbatim within the command's 1–80 character limit; if it is longer, ask for a shorter title rather than truncating silently.

If the user asks to "rename itself" or "rename this session" without supplying a title, offer one concise contextual suggestion and ask for yes/no or an edit. Run the command only after the owner approves a title; never name the session automatically.

Use an explicit PID or unique label only when the user identifies another session. Never guess from the foreground window, list position, title or project folder. If self-identification fails, run `agents-cli watch list` and ask the user to identify the intended row; do not choose a substitute.

A self-rename receipt with `queued: true` and the intended PID means the request was accepted; do not claim the title has already changed. With `native_rename: true`, report that the native saved-session rename is queued and the watcher will use the harness's native rename command or dialog when idle. With `native_rename: false`, report that only the window/tab title and watcher row are queued for rename; the harness has no verified native saved-session rename, so do not claim its saved session name changed.

On a machine without the command or a running watcher, report the exact error. Do not install software, send keystrokes, switch desktops or change settings to work around it.
