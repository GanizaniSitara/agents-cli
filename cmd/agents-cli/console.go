//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ---- parent side: run the hidden helper -----------------------------------

type peekResult struct {
	ComposerDim      bool `json:"composer_dim,omitempty"`
	accessDenied     bool
	ComposerStartRow int      `json:"composer_start_row,omitempty"` // one-based; zero means unverified
	CursorRow        int      `json:"cursor_row,omitempty"`         // one-based; zero means outside window
	CursorPrefix     string   `json:"cursor_prefix,omitempty"`
	Title            string   `json:"title"`
	Lines            []string `json:"lines"`
	Width            int      `json:"width"`
	Error            string   `json:"error,omitempty"`
}

// runHelper re-executes this binary as a detached child so it can attach to
// the target console without disturbing the caller's own console.
func runHelper(args ...string) ([]byte, error) {
	return runHelperInput("", args...)
}

// Prompt contents travel through an inherited pipe, never child argv.
func helperCommand(ctx context.Context, exe, input string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, exe, append([]string{"_attach"}, args...)...)
	cmd.Stdin = strings.NewReader(input)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS, HideWindow: true}
	return cmd
}

func runHelperInput(input string, args ...string) ([]byte, error) {
	if len(args) >= 2 && consoleIdentityOperation(args[0]) {
		pid, err := strconv.ParseUint(args[1], 10, 32)
		if err != nil {
			return nil, err
		}
		started := startTime(uint32(pid))
		if started.IsZero() {
			return nil, errors.New("cannot identify console target start time")
		}
		args = append([]string(nil), args...)
		args[1] += ":" + started.Format(time.RFC3339Nano)
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(operationContext, 15*time.Second)
	defer cancel()
	cmd := helperCommand(ctx, exe, input, args...)
	// A descendant retaining a pipe must not keep Output waiting indefinitely.
	cmd.WaitDelay = 250 * time.Millisecond
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("console helper timed out: %w", ctx.Err())
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(out) > 0 {
			return out, nil // helper reported a structured error on stdout
		}
		return nil, fmt.Errorf("console helper: %v", err)
	}
	return out, nil
}

func peek(pid uint32, above int) (*peekResult, error) {
	out, err := runHelper("peek", strconv.FormatUint(uint64(pid), 10), strconv.Itoa(above))
	if err != nil {
		return nil, err
	}
	var r peekResult
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, errors.New("console helper returned invalid JSON")
	}
	if r.Error != "" {
		return &r, errors.New(r.Error)
	}
	return &r, nil
}

func inject(pid uint32, text string, enter bool) error {
	e := "0"
	if enter {
		e = "1"
	}
	out, err := runHelperInput(text, "inject", strconv.FormatUint(uint64(pid), 10), e)
	if err != nil {
		return err
	}
	return helperErr(out)
}

// vtKeys are typed as characters for TUIs that read VT input (Textual, i.e.
// Mistral Vibe). Such apps ignore a bare arrow VK with no character, and hold a
// lone ESC until the next byte arrives, so escape uses the unambiguous
// CSI-u form instead.
var vtKeys = map[string]string{
	"escape": "\x1b[27u", "esc": "\x1b[27u",
	"up": "\x1b[A", "down": "\x1b[B", "right": "\x1b[C", "left": "\x1b[D",
}

// keyFor sends a named key the way the tool reads it.
func keyFor(pid uint32, tool, key string) error {
	if err := auditKeyDispatch(pid, tool, strings.ToLower(key)); err != nil {
		return err
	}
	if seq, ok := vtKeys[strings.ToLower(key)]; ok && tool == "vibe" {
		return inject(pid, seq, false)
	}
	return sendKey(pid, key)
}

func sendKey(pid uint32, key string) error {
	out, err := runHelper("key", strconv.FormatUint(uint64(pid), 10), key)
	if err != nil {
		return err
	}
	return helperErr(out)
}

func helperErr(out []byte) error {
	var r struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return errors.New("console helper returned invalid JSON")
	}
	if r.Error != "" {
		return errors.New(r.Error)
	}
	return nil
}

// ---- child side: attached to the target console ----------------------------

var (
	k32                         = windows.NewLazySystemDLL("kernel32.dll")
	pAttachConsole              = k32.NewProc("AttachConsole")
	pFreeConsole                = k32.NewProc("FreeConsole")
	pGetConsoleTitleW           = k32.NewProc("GetConsoleTitleW")
	pGetConsoleScreenBufferInfo = k32.NewProc("GetConsoleScreenBufferInfo")
	pReadConsoleOutputW         = k32.NewProc("ReadConsoleOutputW")
	pWriteConsoleInputW         = k32.NewProc("WriteConsoleInputW")
	pPeekConsoleInputW          = k32.NewProc("PeekConsoleInputW")
	pFlushConsoleInputBuffer    = k32.NewProc("FlushConsoleInputBuffer")
)

type coord struct{ X, Y int16 }
type smallRect struct{ Left, Top, Right, Bottom int16 }
type screenBufferInfo struct {
	Size       coord
	Cursor     coord
	Attributes uint16
	Window     smallRect
	MaxWindow  coord
}

// inputRecord is INPUT_RECORD with the KEY_EVENT_RECORD union member, 20 bytes.
type inputRecord struct {
	EventType   uint16
	_           uint16
	KeyDown     int32
	RepeatCount uint16
	VK          uint16
	Scan        uint16
	Char        uint16
	Ctrl        uint32
}

const (
	keyEvent        = 0x0001
	leftCtrlPressed = 0x0008
	// inputVKPacket is VK_PACKET, the virtual key used for injected unicode
	// characters. Real keyboards never produce it, so pending console input
	// carrying it is attributable to our own staging.
	inputVKPacket = 0xE7
)

func helperMain(args []string) error {
	if len(args) < 2 {
		return errors.New("_attach needs an op and a pid")
	}
	pidText, expected, _ := strings.Cut(args[1], ":")
	if consoleIdentityOperation(args[0]) {
		if _, err := time.Parse(time.RFC3339Nano, expected); err != nil {
			return errors.New("console helper requires target start time")
		}
		helperTargetStart = expected
	}
	pid64, err := strconv.ParseUint(pidText, 10, 32)
	if err != nil {
		return err
	}
	pid := uint32(pid64)
	var result interface{}
	switch args[0] {
	case "shelf-present":
		var entry shelfEntry
		if err := json.NewDecoder(io.LimitReader(os.Stdin, 16384)).Decode(&entry); err != nil || entry.ResumedPID != pid {
			return errors.New("Invalid resume identity")
		}
		result = errJSON(shelfPresent(entry))
	case "name-review", "name-apply", "name-suggest":
		var review watchNameReview
		if err := json.NewDecoder(io.LimitReader(os.Stdin, 16384)).Decode(&review); err != nil || review.Sample.PID != pid {
			return errors.New("invalid naming identity")
		}
		if args[0] == "name-review" {
			result = watchNameDialog(review, true)
		} else if args[0] == "name-suggest" {
			name, err := watchAskAgentName(review)
			review.Name = name
			if err != nil {
				review.Error = err.Error()
			}
			result = review
		} else {
			if review.Action != "accept" {
				result = errJSON(errors.New("Rename requires explicit confirmation."))
			} else {
				result = errJSON(watchApplyReviewedName(review))
			}
		}
	case "terminal-select", "terminal-title", "terminal-focus":
		var sample watchSample
		if err := json.NewDecoder(io.LimitReader(os.Stdin, 16384)).Decode(&sample); err != nil || sample.PID != pid {
			return errors.New("invalid terminal selection identity")
		}
		if args[0] == "terminal-title" {
			result = watchTerminalHelperResult{Problem: watchDoTerminalTab(sample, true)}
		} else {
			result = watchTerminalAction(sample, args[0])
		}
	case "peek":
		above := 0
		if len(args) > 2 {
			above, _ = strconv.Atoi(args[2])
		}
		result = doPeek(pid, above)
	case "copilot-paste":
		if len(args) != 2 {
			return errors.New("_attach copilot-paste needs pid and text on stdin")
		}
		text, err := io.ReadAll(os.Stdin)
		if err != nil {
			return errors.New("cannot read helper input")
		}
		result = errJSON(doCopilotPaste(pid, string(text)))
	case "inject":
		if len(args) != 3 {
			return errors.New("_attach inject needs pid, enter and text on stdin")
		}
		text, err := io.ReadAll(os.Stdin)
		if err != nil {
			return errors.New("cannot read helper input")
		}
		result = errJSON(doInject(pid, string(text), args[2] == "1"))
	case "key":
		if len(args) < 3 {
			return errors.New("_attach key needs pid, key")
		}
		result = errJSON(doKey(pid, args[2]))
	default:
		return fmt.Errorf("unknown helper op %q", args[0])
	}
	encoded, _ := json.Marshal(result)
	fmt.Println(string(encoded))
	return nil
}

func errJSON(err error) map[string]string {
	if err != nil {
		return map[string]string{"error": err.Error()}
	}
	return map[string]string{}
}

var helperTargetStart string

func consoleIdentityOperation(op string) bool {
	return op == "peek" || op == "inject" || op == "key" || op == "copilot-paste"
}

func attachVerified(pid uint32, expected string, started func(uint32) time.Time, connect func() error) error {
	before := started(pid)
	if expected == "" {
		expected = before.Format(time.RFC3339Nano)
	}
	if before.IsZero() || before.Format(time.RFC3339Nano) != expected {
		return errors.New("console target identity changed before attach")
	}
	if err := connect(); err != nil {
		return err
	}
	if after := started(pid); after.IsZero() || after.Format(time.RFC3339Nano) != expected {
		return errors.New("console target identity changed during attach")
	}
	return nil
}

func attach(pid uint32) error {
	return attachVerified(pid, helperTargetStart, startTime, func() error {
		pFreeConsole.Call()
		r, _, e := pAttachConsole.Call(uintptr(pid))
		if r == 0 {
			return fmt.Errorf("AttachConsole(%d): %w", pid, e)
		}
		return nil
	})
}

func openConsole(name string) (windows.Handle, error) {
	p, _ := windows.UTF16PtrFromString(name)
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", name, err)
	}
	return h, nil
}

func doPeek(pid uint32, above int) *peekResult {
	return peekWithBlankRetry(func() *peekResult { return doPeekOnce(pid, above) }, time.Sleep)
}

// A console can be sampled between AGY's clear and repaint. Retry once with a
// fresh attachment/active-buffer handle; never spin or use stale screen text.
func peekWithBlankRetry(read func() *peekResult, sleep func(time.Duration)) *peekResult {
	r := read()
	if r.Error == "" && len(trimBlankTail(r.Lines)) == 0 {
		sleep(20 * time.Millisecond)
		return read()
	}
	return r
}

func doPeekOnce(pid uint32, above int) *peekResult {
	return doPeekProgress(pid, above, func(string) error { return nil })
}

func doPeekProgress(pid uint32, above int, progress func(string) error) *peekResult {
	r := &peekResult{Lines: []string{}}
	step := func(stage string) bool {
		if err := progress(stage); err != nil {
			r.Error = err.Error()
			return false
		}
		return true
	}
	if !step("read.attach") {
		return r
	}
	if err := attach(pid); err != nil {
		r.Error = err.Error()
		r.accessDenied = errors.Is(err, windows.ERROR_ACCESS_DENIED)
		return r
	}
	return peekAttached(above, step, r)
}

func peekAttached(above int, step func(string) bool, r *peekResult) *peekResult {
	title := make([]uint16, 1024)
	if !step("read.title") {
		return r
	}
	if n, _, _ := pGetConsoleTitleW.Call(uintptr(unsafe.Pointer(&title[0])), uintptr(len(title))); n > 0 {
		r.Title = windows.UTF16ToString(title[:n])
	}
	if !step("read.open") {
		return r
	}
	h, err := openConsole("CONOUT$")
	if err != nil {
		r.Error = err.Error()
		r.accessDenied = errors.Is(err, windows.ERROR_ACCESS_DENIED)
		return r
	}
	defer windows.CloseHandle(h)
	var info screenBufferInfo
	if !step("read.bounds") {
		return r
	}
	if ok, _, e := pGetConsoleScreenBufferInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&info))); ok == 0 {
		r.Error = fmt.Sprintf("GetConsoleScreenBufferInfo: %v", e)
		r.accessDenied = errors.Is(e, windows.ERROR_ACCESS_DENIED)
		return r
	}
	width := int(info.Size.X)
	if width < 1 {
		width = 1
	}
	r.Width = width
	top := int(info.Window.Top) - above
	if top < 0 {
		top = 0
	}
	// Read the visible rectangle in one bounded syscall, rather than one RPC
	// per row. This matters when the watcher samples dozens of consoles.
	count := width * (int(info.Window.Bottom) - top + 1)
	if count <= 0 || count > 1<<20 {
		r.Error = "console rectangle is outside the read limit"
		return r
	}
	cells := make([]consoleCell, count)
	height := int(info.Window.Bottom) - top + 1
	size := uint32(uint16(width)) | uint32(uint16(height))<<16
	want := smallRect{Left: 0, Top: int16(top), Right: int16(width - 1), Bottom: info.Window.Bottom}
	region := want
	if !step("read.screen") {
		return r
	}
	if ok, _, e := pReadConsoleOutputW.Call(uintptr(h), uintptr(unsafe.Pointer(&cells[0])), uintptr(size), 0, uintptr(unsafe.Pointer(&region))); ok == 0 {
		r.Error = fmt.Sprintf("ReadConsoleOutput: %v", e)
		r.accessDenied = errors.Is(e, windows.ERROR_ACCESS_DENIED)
		return r
	}
	if region != want {
		r.Error = "console resized during read"
		return r
	}
	r.Lines = decodeConsoleRows(cells, width)
	if cy, cx := int(info.Cursor.Y)-top, int(info.Cursor.X); cy >= 0 && cy < height && cx >= 0 && cx <= width {
		r.CursorRow = cy + 1
		r.CursorPrefix = decodeConsoleCells(cells[cy*width : cy*width+cx])
		prefix := strings.TrimRight(r.CursorPrefix, " ")
		if cx > 0 && (prefix == "❯" || prefix == "❯\u00a0" || prefix == ">" || prefix == ">\u00a0") {
			r.ComposerStartRow = r.CursorRow
			r.ComposerDim = dimComposerText(cells[cy*width+cx : (cy+1)*width])
		}
	}
	return r
}

// Windows conhost reports Claude's grey suggestion as dark grey (8).
// Ignore padding, but require the whole visible text to have that colour.
func dimComposerText(cells []consoleCell) bool {
	seen := false
	for _, cell := range cells {
		if cell.char == 0 || cell.char == ' ' || cell.char == '\u00a0' {
			continue
		}
		if cell.attributes&0xff != 8 {
			return false
		}
		seen = true
	}
	return seen
}

// Win32 CHAR_INFO is one UTF-16 code unit and one attribute word per cell.
type consoleCell struct{ char, attributes uint16 }

func decodeConsoleCells(cells []consoleCell) string {
	const trailingCell = 0x0200 // COMMON_LVB_TRAILING_BYTE
	units := make([]uint16, 0, len(cells))
	for _, cell := range cells {
		// A double-cell BMP glyph repeats in its trailing cell. A UTF-16
		// low surrogate carries text and must survive even if flagged.
		if cell.attributes&trailingCell != 0 && !(cell.char >= 0xdc00 && cell.char <= 0xdfff) {
			continue
		}
		units = append(units, cell.char)
	}
	return strings.ReplaceAll(strings.ReplaceAll(string(utf16.Decode(units)), "\x00", ""), "\x0f", "")
}

func decodeConsoleRows(cells []consoleCell, width int) []string {
	lines := make([]string, 0, len(cells)/width)
	for len(cells) >= width {
		lines = append(lines, cleanConsoleLine(decodeConsoleCells(cells[:width])))
		cells = cells[width:]
	}
	return lines
}

// Legacy conhost paints Claude's charset-reset SI as a buffer cell. It is
// output debris, not composer input; omit it before returning/classifying lines.
func cleanConsoleLine(line string) string {
	return strings.TrimRight(strings.ReplaceAll(strings.ReplaceAll(line, "\x00", ""), "\x0f", ""), " ")
}

func writeInput(h windows.Handle, recs []inputRecord) error {
	if len(recs) == 0 {
		return nil
	}
	var written uint32
	ok, _, e := pWriteConsoleInputW.Call(uintptr(h), uintptr(unsafe.Pointer(&recs[0])), uintptr(len(recs)), uintptr(unsafe.Pointer(&written)))
	if ok == 0 {
		return fmt.Errorf("WriteConsoleInput: %v", e)
	}
	return nil
}

// pendingInputRecords peeks the console input buffer without removing events,
// so a caller can attribute pending keys before deciding to discard them.
func pendingInputRecords(h windows.Handle, max int) ([]inputRecord, error) {
	recs := make([]inputRecord, max)
	var n uint32
	ok, _, e := pPeekConsoleInputW.Call(uintptr(h), uintptr(unsafe.Pointer(&recs[0])), uintptr(max), uintptr(unsafe.Pointer(&n)))
	if ok == 0 {
		return nil, fmt.Errorf("PeekConsoleInput: %v", e)
	}
	if int(n) >= max {
		return nil, errors.New("console input buffer has too many pending events to verify")
	}
	return recs[:n], nil
}

// stagedInputPending reports whether every pending console input event was
// written by this staging: only VK_PACKET key events whose key-down characters
// form a suffix of the staged text (the TUI may already have consumed a
// prefix). Anything else means real keyboard input is pending and must not be
// discarded.
func stagedInputPending(staged string, recs []inputRecord) bool {
	if len(recs) == 0 {
		return false
	}
	var downs []uint16
	for _, r := range recs {
		if r.EventType != keyEvent || r.VK != inputVKPacket {
			return false
		}
		if r.KeyDown != 0 {
			if r.Char == 0 {
				return false
			}
			downs = append(downs, r.Char)
		}
	}
	if len(downs) == 0 {
		return false
	}
	var units []uint16
	for _, r := range staged {
		units = append(units, utf16Units(r)...)
	}
	if len(downs) > len(units) {
		return false
	}
	offset := len(units) - len(downs)
	for i, u := range downs {
		if u != units[offset+i] {
			return false
		}
	}
	return true
}

// flushStagedInput discards pending console input, but only when every pending
// event is attributable to the staged text. A failed rename must not leave its
// keystrokes behind for a later Enter to submit, and must never eat keys the
// owner typed. It returns the number of events removed.
func flushStagedInput(h windows.Handle, staged string) (int, error) {
	recs, err := pendingInputRecords(h, 512)
	if err != nil {
		return 0, err
	}
	if !stagedInputPending(staged, recs) {
		return 0, nil
	}
	if ok, _, e := pFlushConsoleInputBuffer.Call(uintptr(h)); ok == 0 {
		return 0, fmt.Errorf("FlushConsoleInputBuffer: %v", e)
	}
	return len(recs), nil
}

func keyPair(vk, ch uint16, ctrl uint32) []inputRecord {
	return []inputRecord{
		{EventType: keyEvent, KeyDown: 1, RepeatCount: 1, VK: vk, Char: ch, Ctrl: ctrl},
		{EventType: keyEvent, KeyDown: 0, RepeatCount: 1, VK: vk, Char: ch, Ctrl: ctrl},
	}
}

// enterDelay scales the pause before pressing Enter based on text length:
// TUIs (especially Codex) treat rapid bursts as pastes and ignore or swallow
// an Enter that arrives inside the burst window.
func enterDelay(textLen int) time.Duration {
	if textLen <= 0 {
		return 150 * time.Millisecond
	}
	d := 500*time.Millisecond + time.Duration(textLen/200)*100*time.Millisecond
	if d > 4*time.Second {
		return 4 * time.Second
	}
	return d
}

// doInject types text into the target's input buffer. The Enter goes in a
// second write after a pause: TUIs treat a fast burst as a paste and turn a
// trailing CR into a newline instead of a submit.
func doInject(pid uint32, text string, enter bool) error {
	if err := attach(pid); err != nil {
		return err
	}
	h, err := openConsole("CONIN$")
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return injectInput(func(recs []inputRecord) error { return writeInput(h, recs) }, time.Sleep, text, enter)
}

// Keep transport ordering testable without attaching to a real console.
func injectInput(write func([]inputRecord) error, sleep func(time.Duration), text string, enter bool) error {
	if text != "" {
		recs := make([]inputRecord, 0, len(text)*2)
		for _, r := range text {
			for _, u := range utf16Units(r) {
				recs = append(recs, keyPair(inputVKPacket, u, 0)...)
			}
		}
		if err := write(recs); err != nil {
			return err
		}
	}
	if enter {
		sleep(enterDelay(len([]rune(text))))
		return write(keyPair(0x0D, '\r', 0))
	}
	return nil
}

func utf16Units(r rune) []uint16 {
	if r < 0x10000 {
		return []uint16{uint16(r)}
	}
	r -= 0x10000
	return []uint16{uint16(0xD800 + (r >> 10)), uint16(0xDC00 + (r & 0x3FF))}
}

var namedKeys = map[string]struct {
	vk, ch uint16
	ctrl   uint32
}{
	"enter":     {0x0D, '\r', 0},
	"escape":    {0x1B, 0x1B, 0},
	"esc":       {0x1B, 0x1B, 0},
	"tab":       {0x09, '\t', 0},
	"backspace": {0x08, '\b', 0},
	"up":        {0x26, 0, 0},
	"down":      {0x28, 0, 0},
	"left":      {0x25, 0, 0},
	"right":     {0x27, 0, 0},
	"ctrl-c":    {0x43, 0x03, leftCtrlPressed},
	"ctrl-u":    {0x55, 0x15, leftCtrlPressed},
	"ctrl-d":    {0x44, 0x04, leftCtrlPressed},
	"ctrl-l":    {0x4C, 0x0C, leftCtrlPressed},
}

func doKey(pid uint32, name string) error {
	k, ok := namedKeys[strings.ToLower(name)]
	if !ok {
		return fmt.Errorf("unknown key %q", name)
	}
	if err := attach(pid); err != nil {
		return err
	}
	h, err := openConsole("CONIN$")
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return writeInput(h, keyPair(k.vk, k.ch, k.ctrl))
}
