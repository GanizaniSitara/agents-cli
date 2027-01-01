package main

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

var errOpenCodeNoSession = errors.New("OpenCode has no active session to rename; window/tab rename is still available.")

func exactOpenCodeRenameInput(frame *peekResult, text string, cleanup bool) bool {
	if watchRenameState("opencode", frame.Lines) != "idle" || renameMenu("opencode", frame.Lines) {
		return false
	}
	composer, ok := screenComposer("opencode", frame.Lines)
	if !ok || composer.draft == "" || composer.draft != text || pastedContentRe.MatchString(composer.draft) {
		return false
	}
	inputRow := composer.start + 1
	if frame.CursorRow != inputRow+1 {
		return false
	}
	_, body, ok := opencodeBarRow(frame.Lines[inputRow])
	if !ok || body != text {
		return false
	}
	for _, row := range []int{composer.start, composer.start + 2} {
		_, extra, ok := opencodeBarRow(frame.Lines[row])
		if !ok || extra != "" {
			return false
		}
	}
	return !cleanup || frame.CursorPrefix == frame.Lines[inputRow]
}

type openCodeDialogFrame struct {
	input       int
	left, right int
}

// The rename dialog is an overlay, so unrelated sidebar text can share its
// rows. The title, input and footer positions, plus the cursor, identify the
// editable field; the title's esc column bounds the overlay on the right.
func opencodeRenameDialogFrame(lines []string) (openCodeDialogFrame, bool) {
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "Rename Session") || !strings.HasSuffix(trimmed, "esc") {
			continue
		}
		input, footer := i+2, i+6
		if input >= len(lines) || footer >= len(lines) {
			continue
		}
		left := len(line) - len(strings.TrimLeft(line, " "))
		esc := strings.LastIndex(line, "esc")
		if esc < 0 || len(lines[input]) < left || lines[input][:left] != strings.Repeat(" ", left) {
			continue
		}
		if !strings.HasPrefix(lines[footer], strings.Repeat(" ", left)+"enter submit") {
			continue
		}
		right := len([]rune(line[:esc])) + len([]rune("esc"))
		if right <= left {
			continue
		}
		return openCodeDialogFrame{input: input, left: left, right: right}, true
	}
	return openCodeDialogFrame{}, false
}

func opencodeDialogSegment(line string, frame openCodeDialogFrame) string {
	runes := []rune(line)
	if frame.left >= len(runes) {
		return ""
	}
	end := frame.right
	if end > len(runes) {
		end = len(runes)
	}
	return string(runes[frame.left:end])
}

// opencodeDialogDraft accepts only a single-line field with the caret at its
// end. A wrapped or concurrently edited field is refused rather than submitted
// on a guess. "Enter text" is a placeholder only when the caret precedes it.
func opencodeDialogDraft(r *peekResult) (string, bool) {
	frame, ok := opencodeRenameDialogFrame(r.Lines)
	if !ok || r.CursorRow != frame.input+1 {
		return "", false
	}
	raw := strings.TrimRight(opencodeDialogSegment(r.Lines[frame.input], frame), " ")
	prefix := strings.TrimRight(opencodeDialogSegment(r.CursorPrefix, frame), " ")
	if raw == "Enter text" && prefix == "" {
		return "", true
	}
	if raw != prefix {
		return "", false
	}
	return raw, true
}

func opencodeSessionHeaderName(lines []string, name string) bool {
	for _, line := range lines {
		_, text, ok := opencodeBarRow(line)
		if ok && text == name {
			return true
		}
	}
	return false
}

func opencodeNativeTitle(title, name string) bool {
	return title == name || title == "OC | "+name
}

// OpenCode's native /rename opens a dialog rather than accepting a name as a
// command argument. Its default Ctrl+R keybind opens the same dialog and avoids
// the shared rename-session adapter's slash-command autocomplete shadowing it.
func watchRenameOpenCode(name string, validate func() error, read func() (*peekResult, error), write func([]inputRecord) error, pause func() error) (string, error) {
	if !watchValidName(name) {
		return "", errors.New("Session rename is unavailable or name is invalid.")
	}
	if err := validate(); err != nil {
		return "", err
	}
	before, err := read()
	if err != nil {
		return "", err
	}
	if !renameInputReady("opencode", before) {
		if watchRenameState("opencode", before.Lines) == "busy" {
			return "", errors.New(watchRenameBusy)
		}
		return "", errors.New(watchRenameDraft)
	}
	if opencodeComposerPlaceholder(before.Lines) {
		return "", errOpenCodeNoSession
	}
	key := namedKeys["ctrl-r"]
	if err := write(keyPair(key.vk, key.ch, key.ctrl)); err != nil {
		return "", err
	}

	wait := func(accept func(*peekResult) bool, timeout error) (*peekResult, error) {
		for {
			if err := pause(); err != nil {
				return nil, timeout
			}
			if err := validate(); err != nil {
				return nil, err
			}
			frame, err := read()
			if err != nil {
				return nil, err
			}
			if accept(frame) {
				return frame, nil
			}
		}
	}

	dialog, err := wait(func(frame *peekResult) bool {
		_, ok := opencodeRenameDialogFrame(frame.Lines)
		return ok
	}, errRenameUnconfirmed)
	if err != nil {
		return "", err
	}
	if _, ok := opencodeDialogDraft(dialog); !ok {
		return "", errRenameChanged
	}
	key = namedKeys["ctrl-u"]
	if err := write(keyPair(key.vk, key.ch, key.ctrl)); err != nil {
		return "", err
	}
	if _, err = wait(func(frame *peekResult) bool {
		draft, ok := opencodeDialogDraft(frame)
		return ok && draft == ""
	}, errRenameChanged); err != nil {
		return "", err
	}
	if err := injectInput(write, time.Sleep, name, false); err != nil {
		return "", fmt.Errorf("Rename write uncertain; inspect the OpenCode dialog: %w", err)
	}
	if _, err = wait(func(frame *peekResult) bool {
		draft, ok := opencodeDialogDraft(frame)
		return ok && draft == name
	}, errRenameChanged); err != nil {
		return "", err
	}

	// Never retry Enter or send cleanup keys after this point: submission may
	// already have succeeded even if the following screen read fails.
	key = namedKeys["enter"]
	if err := write(keyPair(key.vk, key.ch, key.ctrl)); err != nil {
		return "", err
	}
	after, err := wait(func(frame *peekResult) bool {
		if _, ok := opencodeRenameDialogFrame(frame.Lines); ok {
			return false
		}
		return opencodeNativeTitle(frame.Title, name) && opencodeSessionHeaderName(frame.Lines, name) && watchRenameComposerEmpty("opencode", frame.Lines)
	}, errRenameUnconfirmed)
	if err != nil {
		return "", err
	}
	return after.Title, nil
}
