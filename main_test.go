package main

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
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
