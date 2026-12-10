package main

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestAppendLogBoundsBytesAndLines(t *testing.T) {
	t.Parallel()
	g := &gui{}
	g.appendLog(strings.Repeat("x", maxLogLineBytes+1))
	if len(g.logLines) != 1 || len(g.logLines[0]) > maxLogLineBytes {
		t.Fatalf("oversized line not bounded: %d lines, %d bytes", len(g.logLines), len(g.logLines[0]))
	}
	if !strings.HasSuffix(g.logLines[0], "… (line truncated)") {
		t.Errorf("truncated line is missing its marker: %q", g.logLines[0][len(g.logLines[0])-32:])
	}

	g = &gui{}
	for range maxLogLines + 100 {
		g.appendLog(strings.Repeat("y", maxLogLineBytes))
	}
	if len(g.logLines) > maxLogLines || g.logBytes > maxLogBytes {
		t.Errorf("log exceeds bounds: %d lines, %d bytes", len(g.logLines), g.logBytes)
	}
	if got := len(strings.Join(g.logLines, "\n")); got != g.logBytes {
		t.Errorf("tracked log size = %d, rendered size = %d", g.logBytes, got)
	}
}

func TestSanitizeDisplay(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain name unchanged", in: "my photo.webp", want: "my photo.webp"},
		{name: "unicode name unchanged", in: "fotoğraf-界.png", want: "fotoğraf-界.png"},
		{name: "escape sequence stripped", in: "a\x1b[31mred\x1b[0m", want: "a[31mred[0m"},
		{name: "newline and tab stripped", in: "a\nb\tc", want: "abc"},
		{name: "DEL and NUL stripped", in: "a\x7f\x00b", want: "ab"},
		{name: "C1 control stripped", in: "a\u009bb", want: "ab"},
		{name: "invalid UTF-8 stripped", in: "a" + string([]byte{0xff}) + "b", want: "ab"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := sanitizeDisplay(tt.in); got != tt.want {
				t.Errorf("sanitizeDisplay(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestQueueLogBoundsPendingAndReportsDrops(t *testing.T) {
	t.Parallel()
	// Pretend a flush is already queued: queueLog then must not call into
	// Fyne, which is not running in a unit test.
	g := &gui{logScheduled: true}
	line := strings.Repeat("x", maxLogLineBytes)
	for range maxPendingLogLines + 100 {
		g.queueLog(line)
	}
	if len(g.logPending) == 0 || len(g.logPending) > maxPendingLogLines {
		t.Fatalf("pending queue has %d lines, want between 1 and %d", len(g.logPending), maxPendingLogLines)
	}
	if g.logPendingBytes > maxPendingLogBytes {
		t.Fatalf("pending queue has %d bytes, want at most %d", g.logPendingBytes, maxPendingLogBytes)
	}
	if g.logDropped == 0 {
		t.Fatal("queue never reported drops under sustained output")
	}

	g.flushLog()
	if g.logPending != nil || g.logPendingBytes != 0 || g.logDropped != 0 || g.logScheduled {
		t.Errorf("flush left queue state behind: lines=%d bytes=%d dropped=%d scheduled=%v",
			len(g.logPending), g.logPendingBytes, g.logDropped, g.logScheduled)
	}
	joined := strings.Join(g.logLines, "\n")
	if !strings.Contains(joined, "dropped ") || !strings.Contains(joined, "could not keep up") {
		t.Errorf("dropped lines were not reported: %q", joined[:min(200, len(joined))])
	}
	if len(g.logLines) > maxLogLines || g.logBytes > maxLogBytes {
		t.Errorf("visible log exceeds bounds: %d lines, %d bytes", len(g.logLines), g.logBytes)
	}
}

func TestQueueLogCountsEmptyLines(t *testing.T) {
	t.Parallel()
	g := &gui{logScheduled: true}
	for range maxPendingLogLines + 10 {
		g.queueLog("")
	}
	if len(g.logPending) != maxPendingLogLines {
		t.Errorf("pending queue has %d empty lines, want %d", len(g.logPending), maxPendingLogLines)
	}
	if g.logDropped != 10 {
		t.Errorf("dropped %d empty lines, want 10", g.logDropped)
	}
}

func TestAppendLogTruncationPreservesUTF8(t *testing.T) {
	t.Parallel()
	g := &gui{}
	g.appendLog(strings.Repeat("界", maxLogLineBytes))
	if !utf8.ValidString(g.logLines[0]) {
		t.Fatal("truncating a multibyte log line produced invalid UTF-8")
	}
	if len(g.logLines[0]) > maxLogLineBytes {
		t.Fatalf("line has %d bytes, want at most %d", len(g.logLines[0]), maxLogLineBytes)
	}
}

func TestParseCLIArgs(t *testing.T) {
	t.Parallel()
	wd, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		args       []string
		wantNoTray bool
		wantFiles  []string
	}{
		{
			name:       "empty args",
			args:       nil,
			wantNoTray: false,
			wantFiles:  []string{},
		},
		{
			name:       "no tray and unknown flag ignored",
			args:       []string{"--no-tray", "--unknown", "photo.png"},
			wantNoTray: true,
			wantFiles:  []string{filepath.Join(wd, "photo.png")},
		},
		{
			name:       "double dash allows leading dash file",
			args:       []string{"--no-tray", "--", "-dashed.png", "--literal.jpg"},
			wantNoTray: true,
			wantFiles: []string{
				filepath.Join(wd, "-dashed.png"),
				filepath.Join(wd, "--literal.jpg"),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gotNoTray, gotFiles := parseCLIArgs(tt.args)
			if gotNoTray != tt.wantNoTray {
				t.Errorf("noTray = %v, want %v", gotNoTray, tt.wantNoTray)
			}
			if !reflect.DeepEqual(gotFiles, tt.wantFiles) {
				t.Errorf("files = %v, want %v", gotFiles, tt.wantFiles)
			}
		})
	}
}

func TestImageExtListMatchesImageExts(t *testing.T) {
	t.Parallel()
	list := imageExtList()
	if len(list) != len(imageExts) {
		t.Fatalf("imageExtList() has %d entries, want %d", len(list), len(imageExts))
	}
	for _, ext := range list {
		if !imageExts[ext] {
			t.Errorf("imageExtList() has %q, which imageExts does not accept", ext)
		}
		if !strings.HasPrefix(ext, ".") || ext != strings.ToLower(ext) {
			t.Errorf("imageExtList() entry %q is not a lowercase dotted extension", ext)
		}
	}
	if !slices.IsSorted(list) {
		t.Errorf("imageExtList() is not sorted: %v", list)
	}
	if !slices.Contains(list, ".png") || !slices.Contains(list, ".webp") {
		t.Errorf("imageExtList() lost a core format: %v", list)
	}
}

func TestConflictValue(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in, want string
	}{
		{"rename (default)", "rename"},
		{"skip", "skip"},
		{"overwrite", "overwrite"},
		{"ask", "ask"},
		{"bogus falls back to rename", "rename"},
		{"", "rename"},
	}
	for _, tt := range tests {
		if got := conflictValue(tt.in); got != tt.want {
			t.Errorf("conflictValue(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestConflictLabelsMatchCLIChoices(t *testing.T) {
	t.Parallel()
	want := []string{"rename (default)", "skip", "overwrite", "ask"}
	if !reflect.DeepEqual(conflictLabels, want) {
		t.Errorf("conflictLabels = %v, want %v", conflictLabels, want)
	}
	for _, label := range conflictLabels {
		value := conflictValue(label)
		if !validConflicts[value] {
			t.Errorf("label %q maps to %q, which the CLI would refuse", label, value)
		}
	}
}

// A job that just ended dismisses whatever prompt is blocked and clears the
// recorded state under one lock, so the dialog of a job starting right
// after it can never receive that stale answer, and a full channel or no
// dialog at all can never stall the path whose job must finish.
func TestAnswerConflictReleasesBlockedPrompt(t *testing.T) {
	t.Parallel()
	g := &gui{}
	ch := make(chan string, 1)
	g.conflictAnswer = ch

	g.answerConflict("skip")
	select {
	case v := <-ch:
		if v != "skip" {
			t.Errorf("delivered %q, want skip", v)
		}
	default:
		t.Fatal("answerConflict did not release the blocked prompt")
	}
	if g.conflictDialog != nil || g.conflictAnswer != nil {
		t.Errorf("dismissal left state behind: dialog=%v answer=%v", g.conflictDialog, g.conflictAnswer)
	}

	// Nothing open: a late dismissal must be a no-op that never blocks.
	done := make(chan struct{})
	go func() {
		g.answerConflict("overwrite")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("answerConflict blocked with no dialog open")
	}

	// A second dismissal already delivered into a full buffer must not block.
	ch2 := make(chan string, 1)
	ch2 <- "rename"
	g.conflictAnswer = ch2
	done = make(chan struct{})
	go func() {
		g.hideConflictDialog("skip")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("hideConflictDialog blocked on a full answer channel")
	}
	if v := <-ch2; v != "rename" {
		t.Errorf("full channel held %q, want the original rename", v)
	}
}

func TestHideConflictDialogDeliversOnce(t *testing.T) {
	t.Parallel()
	g := &gui{}
	ch := make(chan string, 1)
	g.conflictAnswer = ch

	g.hideConflictDialog("rename")
	if v := <-ch; v != "rename" {
		t.Errorf("delivered %q, want rename", v)
	}
	if g.conflictAnswer != nil {
		t.Error("hideConflictDialog left its channel installed")
	}
}
