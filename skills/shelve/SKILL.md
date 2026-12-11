---
name: shelve
description: Request shelving of the current agent session through agents-cli, saving its conversation for later resume and closing its window immediately. Use when the user asks to shelve or store this session.
---

Run `agents-cli shelve self`.

If the command returns `shelving_requested: true`, report that shelving was requested. Finish the turn.

Use an explicit PID or unique label only when the user identifies another session. If self-identification fails, run `agents-cli watch list` and ask which row; never guess from a title, foreground window, list position or project folder.

Verified shelving currently supports Claude and Codex only. Other providers must remain open; explain that limit rather than saving an unverified resume command. Retrieve saved sessions from `agents-cli shelf ui` using Resume, or `agents-cli shelf resume ID` after identifying an exact saved entry with `agents-cli shelf list`.

Do not install software, force-stop a process, discard a draft, switch desktops, or claim success from the review-opened receipt.
