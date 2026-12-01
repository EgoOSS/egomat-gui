package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestValidSuffix(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{name: "empty suffix", in: "", want: true},
		{name: "plain suffix", in: "-web", want: true},
		{name: "path separator rejected", in: "a/b", want: false},
		{name: "newline rejected", in: "bad\nname", want: false},
		{name: "tab rejected", in: "bad\tname", want: false},
		{name: "escape rejected", in: "bad\x1bname", want: false},
		{name: "del rejected", in: "bad\x7fname", want: false},
		{name: "C1 control rejected", in: "bad\u009bname", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := validSuffix(tt.in); got != tt.want {
				t.Errorf("validSuffix(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestIsLosslessFormat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		format string
		want   bool
	}{
		{name: "png is lossless", format: "png", want: true},
		{name: "tiff uppercase is lossless", format: "TIFF", want: true},
		{name: "webp is lossy", format: "webp", want: false},
		{name: "jpg is lossy", format: "jpg", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isLosslessFormat(tt.format); got != tt.want {
				t.Errorf("isLosslessFormat(%q) = %v, want %v", tt.format, got, tt.want)
			}
		})
	}
}

func TestValidGeometry(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{name: "width only", in: "1920", want: true},
		{name: "width and height", in: "1920x1080", want: true},
		{name: "uppercase X", in: "1920X1080", want: true},
		{name: "exact dimensions", in: "800x800!", want: true},
		{name: "shrink only", in: "1920x>", want: true},
		{name: "height only", in: "x1080", want: true},
		{name: "percentage", in: "50%", want: true},
		{name: "empty rejected", in: "", want: false},
		{name: "zero width rejected", in: "0", want: false},
		{name: "zero dimensions rejected", in: "0x0", want: false},
		{name: "zero height rejected", in: "1920x0", want: false},
		{name: "triple dimensions rejected", in: "100x200x300", want: false},
		{name: "leading modifier rejected", in: "<>100", want: false},
		{name: "non-numeric rejected", in: "abc", want: false},
		{name: "shell metacharacters rejected", in: "1920;rm -rf /", want: false},
		{name: "leading dash rejected", in: "-1920", want: false},
		{name: "punctuation only rejected", in: "!!!", want: false},
		{name: "modifiers only rejected", in: "<>", want: false},
		{name: "overlong rejected", in: "1234567890123456789012345678901234567890", want: false},
		{name: "max side accepted", in: "100000", want: true},
		{name: "max sides accepted", in: "100000x100000", want: true},
		{name: "max percent accepted", in: "10000%", want: true},
		{name: "leading zeros accepted", in: "000100", want: true},
		{name: "over-cap side rejected", in: "100001", want: false},
		{name: "huge side rejected", in: "9999999999", want: false},
		{name: "absurd side rejected", in: "99999999999999999999", want: false},
		{name: "over-cap percent rejected", in: "10001%", want: false},
		{name: "huge percent rejected", in: "50000%", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := validGeometry(tt.in); got != tt.want {
				t.Errorf("validGeometry(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestDefaultQuality(t *testing.T) {
	t.Parallel()
	if got := defaultQuality("jpg"); got != 88 {
		t.Errorf("defaultQuality(jpg) = %v, want 88", got)
	}
	if got := defaultQuality("AVIF"); got != 60 {
		t.Errorf("defaultQuality(AVIF) = %v, want 60", got)
	}
	if got := defaultQuality("webp"); got != 82 {
		t.Errorf("defaultQuality(webp) = %v, want 82", got)
	}
	if got := defaultQuality("pdf"); got != 90 {
		t.Errorf("defaultQuality(pdf) = %v, want 90", got)
	}
}

func TestIsExecutableFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	nonExec := filepath.Join(dir, "plain")
	execFile := filepath.Join(dir, "run")
	if err := os.WriteFile(nonExec, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(execFile, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if isExecutableFile(nonExec) {
		t.Errorf("isExecutableFile(%q) = true, want false", nonExec)
	}
	if !isExecutableFile(execFile) {
		t.Errorf("isExecutableFile(%q) = false, want true", execFile)
	}
	if isExecutableFile(dir) {
		t.Errorf("isExecutableFile(%q) = true for directory, want false", dir)
	}
}

func TestImagesIn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	outside := t.TempDir()

	for _, name := range []string{"b.png", "a.JPG", ".hidden.png", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub.png"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "linked.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "missing.png"), filepath.Join(dir, "broken.png")); err != nil {
		t.Fatal(err)
	}

	got := imagesIn(dir)
	want := []string{filepath.Join(dir, "a.JPG"), filepath.Join(dir, "b.png")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("imagesIn() = %v, want %v", got, want)
	}
}

func TestJobValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		job     job
		wantErr bool
	}{
		{
			name:    "valid convert job",
			job:     job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp", quality: 80},
			wantErr: false,
		},
		{
			name:    "empty files rejected",
			job:     job{action: "convert", format: "webp"},
			wantErr: true,
		},
		{
			name:    "nul byte in file rejected",
			job:     job{action: "convert", files: []string{"/tmp/a\x00.png"}, format: "webp"},
			wantErr: true,
		},
		{
			name:    "nul byte in outdir rejected",
			job:     job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp", outDir: "/out\x00"},
			wantErr: true,
		},
		{
			name:    "out of range quality rejected",
			job:     job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp", quality: 101},
			wantErr: true,
		},
		{
			name:    "invalid geometry rejected",
			job:     job{action: "resize", files: []string{"/tmp/a.png"}, geometry: "0x0"},
			wantErr: true,
		},
		{
			name:    "escape char in suffix rejected",
			job:     job{action: "optimize", files: []string{"/tmp/a.png"}, level: "light", suffix: "x\x1by"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := tt.job.validate()
			if (got != "") != tt.wantErr {
				t.Errorf("validate() = %q, wantErr = %v", got, tt.wantErr)
			}
		})
	}
}

func TestJobArgs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		job  job
		want []string
	}{
		{
			name: "convert with quality and output",
			job: job{
				action: "convert", files: []string{"/tmp/a.png"},
				format: "webp", quality: 80, outDir: "/out", suffix: "-web",
			},
			want: []string{"convert", "-f", "webp", "-q", "80", "-o", "/out", "-s", "-web", "--", "/tmp/a.png"},
		},
		{
			name: "optimize with backup",
			job: job{
				action: "optimize", files: []string{"/tmp/a.jpg"},
				level: "balanced", backup: true,
			},
			want: []string{"optimize", "-l", "balanced", "--backup", "--", "/tmp/a.jpg"},
		},
		{
			name: "resize keeps geometry before files",
			job: job{
				action: "resize", files: []string{"/tmp/a.jpg"},
				geometry: "1920x1080", suffix: "-resized",
			},
			want: []string{"resize", "1920x1080", "-s", "-resized", "--", "/tmp/a.jpg"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := tt.job.args()
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("args() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestJobArgsUnknownAction(t *testing.T) {
	t.Parallel()
	if got := (&job{action: "nope"}).args(); got != nil {
		t.Errorf("args() = %v, want nil", got)
	}
}

func TestRunJobReportsMissingBinary(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	j := &job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp"}
	var lines []string
	err := runJob(ctx, "/nonexistent/egomat", j, func(s string) { lines = append(lines, s) })
	if err == nil {
		t.Fatal("runJob() error = nil, want failure for missing binary")
	}
	if strings.Contains(strings.Join(lines, "\n"), "converted") {
		t.Errorf("runJob() emitted success text: %v", lines)
	}
}

func TestRunJobCancelTerminatesProcessGroup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	marker := filepath.Join(dir, "cleaned")
	script := filepath.Join(dir, "fake-egomat")
	content := "#!/usr/bin/env bash\n" +
		"trap 'echo clean > \"" + marker + "\"; exit 143' TERM\n" +
		"sleep 30 &\n" +
		"echo started\n" +
		"wait\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan struct{})
	j := &job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp"}
	done := make(chan error, 1)
	go func() {
		done <- runJob(ctx, script, j, func(s string) {
			if s == "started" {
				close(started)
			}
		})
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("fake script did not start in time")
	}
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runJob() error = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runJob() did not finish promptly after cancel")
	}

	if _, err := os.Stat(marker); err != nil {
		t.Errorf("expected TERM cleanup marker %s to exist: %v", marker, err)
	}
}

func TestRunJobCancelEscalatesForDescendantHoldingOutput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-egomat")
	pidFile := filepath.Join(dir, "descendant.pid")
	content := "#!/usr/bin/env bash\n" +
		"trap 'exit 0' TERM\n" +
		"(trap '' TERM; printf '%s\\n' \"$BASHPID\" > \"" + pidFile + "\"; exec sleep 30) &\n" +
		"while [ ! -s \"" + pidFile + "\" ]; do sleep 0.01; done\n" +
		"echo started\n" +
		"wait\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan struct{})
	j := &job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp"}
	done := make(chan error, 1)
	go func() {
		done <- runJob(ctx, script, j, func(s string) {
			if s == "started" {
				close(started)
			}
		})
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("fake script did not start in time")
	}
	start := time.Now()
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runJob() error = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Errorf("runJob() took %v to cancel, want at most 5s", elapsed)
		}
		pidBytes, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatalf("reading descendant PID: %v", err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
		if err != nil {
			t.Fatalf("parsing descendant PID: %v", err)
		}
		proc, err := os.FindProcess(pid)
		if err != nil {
			t.Fatalf("finding descendant process: %v", err)
		}
		// cmd.Wait() can return as soon as the descendant closes its pipes,
		// microseconds before the kernel finishes tearing down /proc/<pid>.
		deadline := time.Now().Add(500 * time.Millisecond)
		for {
			if err := proc.Signal(syscall.Signal(0)); err != nil {
				break
			}
			if stat, readErr := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat")); readErr == nil {
				fields := strings.Fields(string(stat[strings.LastIndex(string(stat), ")")+1:]))
				if len(fields) > 0 && fields[0] == "Z" {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Errorf("descendant process %d survived cancellation", pid)
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runJob() hung after a descendant ignored SIGTERM and kept output open")
	}
}

func TestRunJobSerializesEmitAndDisablesProgress(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-egomat")
	content := "#!/usr/bin/env bash\n" +
		"echo \"progress=$EGOMAT_PROGRESS\"\n" +
		"echo \"ui=$EGOMAT_UI\"\n" +
		"for i in $(seq 1 50); do echo \"out-$i\"; echo \"err-$i\" >&2; done\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("EGOMAT_PROGRESS", "on")
	var got []string
	j := &job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp"}
	if err := runJob(context.Background(), script, j, func(line string) {
		got = append(got, line)
	}); err != nil {
		t.Fatalf("runJob() error = %v", err)
	}
	if !slices.Contains(got, "progress=off") {
		t.Errorf("expected EGOMAT_PROGRESS=off in child env, got %v", got[:min(5, len(got))])
	}
	if !slices.Contains(got, "ui=none") {
		t.Errorf("expected EGOMAT_UI=none in child env, got %v", got[:min(5, len(got))])
	}
	if len(got) != 102 {
		t.Errorf("got %d lines, want 102", len(got))
	}
}
