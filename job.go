package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type job struct {
	action     string // convert | optimize | resize
	files      []string
	format     string
	quality    int
	level      string
	geometry   string
	outDir     string
	suffix     string
	onConflict string // rename (default) | skip | overwrite | ask
	backup     bool
	dryRun     bool // plan only: the CLI prints what it would do and writes nothing
	failFast   bool // stop the batch after the first failed file (CLI default: attempt every input)
}

var (
	geometryRe   = regexp.MustCompile(`^([0-9]+%?([xX]([0-9]+%?)?)?|[xX][0-9]+%?)[!<>^]*$`)
	nonzeroDigit = regexp.MustCompile(`[1-9]`)
)

// validConflicts mirrors the CLI's --on-conflict choices exactly; the
// window never offers a policy the CLI would refuse.
var validConflicts = map[string]bool{
	"rename": true, "skip": true, "overwrite": true, "ask": true,
}

// conflictAnswers are the decisions egomat's conflict prompt accepts on
// stdin; ask is a policy, never an answer.
var conflictAnswers = map[string]bool{
	"rename": true, "skip": true, "overwrite": true,
}

// validSuffix mirrors the CLI's suffix_is_safe: a suffix becomes part of
// the output file name, so it must not carry a path separator or any control
// character. The C1 range (U+0080-U+009F) counts too: the CLI strips those
// before display because terminals treat them as escape bytes.
func validSuffix(s string) bool {
	if strings.ContainsRune(s, '/') {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return false
		}
	}
	return true
}

// validFormat and validLevel keep the values the window offers the same
// ones the CLI accepts; anything else is refused before a job is started.
var validFormats = map[string]bool{
	"png": true, "jpg": true, "webp": true, "avif": true, "gif": true,
	"bmp": true, "tiff": true, "ico": true, "pdf": true,
}

var validLevels = map[string]bool{
	"light": true, "balanced": true, "aggressive": true,
}

func isLosslessFormat(format string) bool {
	switch strings.ToLower(format) {
	case "png", "gif", "bmp", "tiff", "tif", "ico":
		return true
	default:
		return false
	}
}

// validGeometry mirrors the CLI's check_geometry: valid ImageMagick
// resize syntax, non-zero dimension digits, bounded in length, and bounded
// in magnitude so nonsense never reaches the backends. The caps match the
// CLI (100000 px per side, 10000% upscale); strings are length-checked
// before parsing so an absurd digit run cannot overflow the conversion.
func validGeometry(g string) bool {
	if len(g) == 0 || len(g) > 32 {
		return false
	}
	if !geometryRe.MatchString(g) {
		return false
	}
	cap := 100000
	if strings.ContainsRune(g, '%') {
		cap = 10000
	}
	bounded := func(n string) bool {
		stripped := strings.TrimLeft(n, "0")
		if stripped == "" {
			return false // zero is rejected by the digit checks below
		}
		if len(stripped) > 6 {
			return false
		}
		v, err := strconv.Atoi(stripped)
		return err == nil && v <= cap
	}
	core := strings.TrimRight(g, "!<>^")
	core = strings.ReplaceAll(core, "%", "")
	if w, h, hasX := strings.Cut(strings.ToLower(core), "x"); hasX {
		if w != "" && !nonzeroDigit.MatchString(w) {
			return false
		}
		if h != "" && !nonzeroDigit.MatchString(h) {
			return false
		}
		if w == "" && h == "" {
			return false
		}
		if w != "" && !bounded(w) {
			return false
		}
		if h != "" && !bounded(h) {
			return false
		}
		return true
	}
	if !nonzeroDigit.MatchString(core) {
		return false
	}
	return bounded(core)
}

func defaultQuality(format string) float64 {
	// Match the defaults documented for the CLI backends.
	switch strings.ToLower(format) {
	case "jpg", "jpeg":
		return 88
	case "avif":
		return 60
	case "pdf":
		return 90
	default:
		return 82
	}
}

func itoa(i int) string { return strconv.Itoa(i) }

// isExecutableFile reports whether path is a regular file the user may run.
//
// A file that anyone other than its owner may write to (group or other) is
// refused: no real install leaves the helper binary writable by others, and
// such a copy is how a second account would replace the program this window
// runs. The refusal happens here, before the path is ever executed.
func isExecutableFile(path string) bool {
	st, err := os.Stat(path)
	if err != nil {
		return false
	}
	if !st.Mode().IsRegular() || st.Mode()&0o111 == 0 {
		return false
	}
	return st.Mode()&0o022 == 0
}

// findEgomat locates the CLI the window delegates to: next to the window's
// own executable first, then on PATH, then in ~/.local/bin.
//
// A candidate that exists but may not be trusted is skipped rather than
// run, and the reason is reported when nothing else is found: the window
// must never quietly delegate to a different binary than the one that was
// on disk.
func findEgomat() (string, error) {
	refused := ""
	reason := ""
	note := func(path string, why string) {
		if refused != "" {
			return
		}
		refused = path
		reason = why
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, name := range []string{"egomat", "egomat.exe"} {
			cand := filepath.Join(dir, name)
			if !existsFile(cand) {
				continue
			}
			if isExecutableFile(cand) {
				return cand, nil
			}
			note(cand, egomatRefusalReason(cand))
		}
	}
	if p, err := exec.LookPath("egomat"); err == nil {
		if isExecutableFile(p) {
			return p, nil
		}
		note(p, egomatRefusalReason(p))
	}
	if home, err := os.UserHomeDir(); err == nil {
		cand := filepath.Join(home, ".local", "bin", "egomat")
		if isExecutableFile(cand) {
			return cand, nil
		}
		note(cand, egomatRefusalReason(cand))
	}
	if refused != "" {
		return "", fmt.Errorf("egomat at %s was not run: %s",
			sanitizeDisplay(refused), reason)
	}
	return "", errors.New("egomat is not on PATH; install the Egomat CLI or place egomat next to egomat-gui")
}

// egomatRefusalReason says why a candidate binary may not be run.
func egomatRefusalReason(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "it cannot be read"
	}
	if st.Mode()&0o111 == 0 {
		return "it is not executable"
	}
	if st.Mode()&0o022 != 0 {
		return "other users may rewrite it; install it with owner-only write permissions"
	}
	return "it cannot be run"
}

// existsFile reports whether path is present on disk, whatever its mode.
// It separates "there is nothing there" from "what is there cannot be
// run", so a refused candidate is reported instead of passed over.
func existsFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// validate reports the first problem with the job settings, or an empty
// string when they are acceptable.
func (j *job) validate() string {
	if len(j.files) == 0 {
		return "add at least one image first"
	}
	for _, f := range j.files {
		if f == "" || strings.IndexByte(f, 0) >= 0 {
			return "input file path is invalid"
		}
	}
	if strings.IndexByte(j.outDir, 0) >= 0 {
		return "output folder path is invalid"
	}
	switch j.action {
	case "convert":
		if !validFormats[strings.ToLower(j.format)] {
			return "choose a supported target format"
		}
		if j.quality < 0 || j.quality > 100 {
			return "quality must be between 1 and 100"
		}
	case "optimize":
		if j.level != "" && !validLevels[strings.ToLower(j.level)] {
			return "choose light, balanced, or aggressive"
		}
	case "resize":
		if j.geometry == "" {
			return "enter a size first, for example 1920 or 1920x1080"
		}
		if !validGeometry(j.geometry) {
			return "size may only contain digits, x, !, <, >, ^ and %"
		}
	default:
		return "choose an action first"
	}
	if !validSuffix(j.suffix) {
		return "the suffix must not contain '/' or control characters"
	}
	if j.onConflict != "" && !validConflicts[j.onConflict] {
		return "conflict policy must be one of: rename, skip, overwrite, ask"
	}
	return ""
}

// dryRunArgs starts the option list for action, leading with --dry-run
// when the job is a plan. Like every option it travels before the --
// separator; the position mirrors the CLI's own examples
// (egomat convert --dry-run -f webp photo.jpg).
func (j *job) dryRunArgs(action string) []string {
	if j.dryRun {
		return []string{action, "--dry-run"}
	}
	return []string{action}
}

// failFastArgs appends --fail-fast once the toggle is set; the CLI's own
// default (attempt every input) is passed as no flag at all. Like every
// option it travels before the -- separator so leading-dash file names
// stay positional inputs.
func (j *job) failFastArgs(args []string) []string {
	if j.failFast {
		return append(args, "--fail-fast")
	}
	return args
}

// conflictArgs appends --on-conflict once the behavior differs from the
// CLI's rename default. Like every option it travels before the --
// separator so leading-dash file names stay positional inputs.
//
// A plan passes skip for ask: egomat never prompts under --dry-run (it
// prints "ask at run time" instead), so a planned job needs no pty, and
// the job that is actually run afterwards still asks through the window.
func (j *job) conflictArgs(args []string) []string {
	policy := j.onConflict
	if j.dryRun && policy == "ask" {
		policy = "skip"
	}
	if policy != "" && policy != "rename" {
		return append(args, "--on-conflict", policy)
	}
	return args
}

// recursiveFlag is egomat's own switch for walking directory inputs with
// the CLI's rules: hidden entries pruned, directory symlinks not followed,
// and non-image files counted as skipped inputs rather than failures. The
// window does not expand or filter directories itself, so a folder works
// the same whether it was dropped, chosen, or named at startup.
const recursiveFlag = "--recursive"

// withFiles appends the input paths after the -- separator. Inputs always
// travel after --, so a leading dash stays part of the name; -- is emitted
// even for an empty list, which leaves the CLI with nothing to read.
//
// recursiveFlag travels before the separator, because the CLI stops reading
// options at --: a flag placed after it would be taken for an input path,
// and the CLI would then look for a file literally named "--recursive"
// instead of walking the folder. The flag is a fixed word and can never be
// mistaken for a file name.
func (j *job) withFiles(args []string) []string {
	if j.hasFolder() {
		args = append(args, recursiveFlag)
	}
	args = append(args, "--")
	args = append(args, j.files...)
	return args
}

// hasFolder reports whether the batch holds a directory. The CLI walks a
// directory only when --recursive is given; without it, a directory input
// is a usage error that stops the batch before it starts.
func (j *job) hasFolder() bool {
	for _, f := range j.files {
		if st, err := os.Stat(f); err == nil && st.IsDir() {
			return true
		}
	}
	return false
}

func (j *job) args() []string {
	switch j.action {
	case "convert":
		args := append(j.dryRunArgs("convert"), "-f", j.format)
		if j.quality > 0 {
			args = append(args, "-q", itoa(j.quality))
		}
		if j.outDir != "" {
			args = append(args, "-o", j.outDir)
		}
		if j.suffix != "" {
			args = append(args, "-s", j.suffix)
		}
		return j.withFiles(j.failFastArgs(j.conflictArgs(args)))
	case "optimize":
		args := j.dryRunArgs("optimize")
		if j.level != "" {
			args = append(args, "-l", j.level)
		}
		if j.backup {
			args = append(args, "--backup")
		}
		if j.outDir != "" {
			args = append(args, "-o", j.outDir)
		}
		if j.suffix != "" {
			args = append(args, "-s", j.suffix)
		}
		return j.withFiles(j.failFastArgs(j.conflictArgs(args)))
	case "resize":
		// Pass options before "--" so leading-dash file names stay positional inputs.
		args := append(j.dryRunArgs("resize"), j.geometry)
		if j.outDir != "" {
			args = append(args, "-o", j.outDir)
		}
		if j.suffix != "" {
			args = append(args, "-s", j.suffix)
		}
		return j.withFiles(j.failFastArgs(j.conflictArgs(args)))
	default:
		return nil
	}
}

const maxOutputLine = 1024 * 1024

type lineWriter struct {
	emit      func(string)
	onPending func(string) // called with the current partial line, if any
	line      []byte
	dropping  bool
}

func (w *lineWriter) Write(p []byte) (int, error) {
	written := len(p)
	for len(p) > 0 {
		end := bytes.IndexByte(p, '\n')
		if end < 0 {
			w.append(p)
			break
		}
		w.append(p[:end])
		w.flushLine()
		p = p[end+1:]
	}
	// A prompt is a partial line by design (no trailing newline); surface
	// it as it grows so a caller can act while the child is still waiting
	// for its answer.
	if w.onPending != nil && len(w.line) > 0 {
		w.onPending(string(w.line))
	}
	return written, nil
}

func (w *lineWriter) append(p []byte) {
	if w.dropping {
		return
	}
	if len(w.line)+len(p) > maxOutputLine {
		w.line = nil
		w.dropping = true
		return
	}
	w.line = append(w.line, p...)
}

func (w *lineWriter) flushLine() {
	if w.dropping {
		w.emit("egomat-gui: output truncated (line exceeds 1 MiB)")
	} else {
		w.emit(string(bytes.TrimSuffix(w.line, []byte{'\r'})))
	}
	w.line = w.line[:0]
	w.dropping = false
}

func (w *lineWriter) flush() {
	if w.dropping || len(w.line) > 0 {
		w.flushLine()
	}
}

// egomat's conflict prompt (--on-conflict ask) is one partial stderr line:
// "egomat: NAME exists. [r]ename (default), [o]verwrite, [s]kip: " with the
// answer read from stdin. The window detects it while it is pending and
// answers it through its own dialog, so the child never opens a UI of its
// own. The prompt carries no trailing newline, so it can only be seen as
// the writer's pending partial line.
//
// The CLI prints the base name through its sanitize_display, so the shown
// name is not always the one on disk: "u<U+202F>x.webp" arrives as
// "ux.webp" and "a<tab>b.webp" as "ab.webp". Matching therefore only trims
// the prefix and the fixed tail. A prefix the window does not expect is
// still a prompt when the tail matches: leaving it unanswered would hang
// the child on its read until the user cancels, so guessing costs nothing.
const (
	conflictPromptPrefix = "egomat: "
	conflictPromptTail   = " exists. [r]ename (default), [o]verwrite, [s]kip: "
)

// conflictPromptName reports the conflicting output file name shown in
// egomat's interactive conflict prompt, or "" when the pending line is
// not that prompt.
func conflictPromptName(pending string) string {
	rest, ok := strings.CutSuffix(pending, conflictPromptTail)
	if !ok {
		return ""
	}
	// Prefer the CLI's own prefix; fall back to whatever narration came
	// before the name, so a changed log prefix cannot hang a job.
	if r, hasPrefix := strings.CutPrefix(rest, conflictPromptPrefix); hasPrefix {
		rest = r
	} else if i := strings.LastIndex(rest, ": "); i >= 0 {
		rest = rest[i+2:]
	}
	if name := strings.TrimSpace(sanitizeDisplay(rest)); name != "" {
		return name
	}
	return ""
}

// writeConflictAnswer feeds the window's decision to egomat's conflict
// prompt on the pty stdin. A missing or unexpected answer writes skip,
// matching the CLI's own behaviour when the prompt reads EOF.
func writeConflictAnswer(master *os.File, askConflict func(string) string, name string) {
	answer := "skip"
	if askConflict != nil {
		if a := askConflict(name); conflictAnswers[a] {
			answer = a
		}
	}
	_, _ = io.WriteString(master, answer+"\n")
}

// injectedEnv are the variables that let another program run code inside
// the child instead of describing it:
//
//   - LD_PRELOAD and LD_AUDIT load a shared object into every process the
//     child starts, so they redirect the backends to another library.
//   - BASH_ENV and ENV are read by a non-interactive shell at startup, so
//     they run a file of the caller's choosing.
//   - IFS and CDPATH change how the shell splits words and searches for
//     files, which is a way to make a script behave differently from what
//     it looks like.
//
// The window's own settings are appended after the inherited environment,
// so they win over anything the parent set.
var injectedEnv = map[string]bool{
	"LD_PRELOAD": true, "LD_AUDIT": true,
	"BASH_ENV": true, "ENV": true,
	"IFS": true, "CDPATH": true,
}

// childEnv builds the environment for egomat: the parent's environment
// without the variables that would inject code into it, plus the window's
// own settings.
func childEnv() []string {
	inherited := os.Environ()
	env := make([]string, 0, len(inherited)+3)
	for _, kv := range inherited {
		name, _, ok := strings.Cut(kv, "=")
		if ok && injectedEnv[name] {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "NO_COLOR=1", "EGOMAT_UI=none", "EGOMAT_PROGRESS=off")
}

func runJob(ctx context.Context, bin string, j *job, emit func(string), askConflict func(string) string) error {
	if j == nil {
		return errors.New("missing job")
	}
	if problem := j.validate(); problem != "" {
		return errors.New(problem)
	}
	args := j.args()
	if len(args) == 0 {
		return errors.New("unknown action")
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	// EGOMAT_UI=none: the window owns all user interaction, so the child
	// must never open its own (dialog) prompts or summary popups.
	// EGOMAT_PROGRESS=off: keep ANSI progress redraws out of the GUI log
	// even if the caller exported EGOMAT_PROGRESS=on.
	// The rest of the environment is the parent's, minus the variables
	// that inject code into the child.
	cmd.Env = childEnv()
	// Put egomat and its image backends in their own process group so
	// cancellation sends SIGTERM to the entire group, letting egomat's trap
	// remove temporary files and stopping orphaned encoders.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	waitDone := make(chan struct{})
	var cancelOnce sync.Once
	var cancelErr error
	cmd.Cancel = func() error {
		cancelOnce.Do(func() {
			if cmd.Process == nil {
				return
			}
			pgid := cmd.Process.Pid
			cancelErr = syscall.Kill(-pgid, syscall.SIGTERM)
			if errors.Is(cancelErr, syscall.ESRCH) {
				cancelErr = nil
			}
			if cancelErr == nil {
				go func() {
					timer := time.NewTimer(2 * time.Second)
					defer timer.Stop()
					select {
					case <-timer.C:
						if err := syscall.Kill(-pgid, 0); err == nil || errors.Is(err, syscall.EPERM) {
							_ = syscall.Kill(-pgid, syscall.SIGKILL)
						}
					case <-waitDone:
					}
				}()
			}
		})
		return cancelErr
	}
	cmd.WaitDelay = 3 * time.Second

	var emitMu sync.Mutex
	safeEmit := func(line string) {
		if emit == nil {
			return
		}
		emitMu.Lock()
		defer emitMu.Unlock()
		emit(line)
	}
	stdout := &lineWriter{emit: safeEmit}
	stderr := &lineWriter{emit: safeEmit}

	// Conflict policy ask: give the child a pty on stdin so egomat's own
	// -t 0 check passes and its conflict prompt appears on stderr, which
	// stays a pipe and keeps feeding the log. The prompt is answered
	// asynchronously so a user thinking in the dialog never blocks the
	// stderr reader, keeping cancellation immediate.
	if j.onConflict == "ask" {
		master, slave, err := openPTY()
		if err != nil {
			return fmt.Errorf("conflict policy ask needs a terminal-like stdin: %w", err)
		}
		defer master.Close()
		defer slave.Close()
		cmd.Stdin = slave
		// The pty echoes every answer back to the master; drain and
		// discard it so the kernel buffer cannot fill during long batches.
		go func() { _, _ = io.Copy(io.Discard, master) }()

		prompts := make(chan string, 1)
		promptDone := make(chan struct{})
		defer close(promptDone)
		var conflictMu sync.Mutex
		conflictBusy := false
		stderr.onPending = func(pending string) {
			name := conflictPromptName(pending)
			if name == "" {
				return
			}
			conflictMu.Lock()
			defer conflictMu.Unlock()
			if conflictBusy {
				return
			}
			select {
			case prompts <- name:
				conflictBusy = true
			default:
			}
		}
		go func() {
			for {
				select {
				case name := <-prompts:
					// Dequeue before answering: the slot is free again for
					// the next prompt the moment this one is taken, while a
					// write that blocks can never hold up the queue.
					conflictMu.Lock()
					conflictBusy = false
					conflictMu.Unlock()
					writeConflictAnswer(master, askConflict, name)
				case <-promptDone:
					return
				}
			}
		}()
	}

	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return context.Canceled
		}
		if errors.Is(err, syscall.E2BIG) {
			return fmt.Errorf("too many inputs for one egomat run; split the selection: %w", err)
		}
		if errors.Is(err, syscall.ENOENT) {
			return errors.New("egomat is no longer available; install the Egomat CLI or fix PATH")
		}
		if errors.Is(err, syscall.EACCES) {
			return errors.New("egomat is not executable; check its permissions or reinstall the CLI")
		}
		return fmt.Errorf("starting egomat: %w", err)
	}

	err := cmd.Wait()
	close(waitDone)
	stdout.flush()
	stderr.flush()
	if errors.Is(ctx.Err(), context.Canceled) {
		return context.Canceled
	}
	if err != nil {
		return fmt.Errorf("egomat %s: %w", j.action, err)
	}
	return nil
}
