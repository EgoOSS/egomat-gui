package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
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

// A binary other users may rewrite is not the program the window should
// delegate to: it is how a second account would replace it. Group-writable
// counts too, since any member of the group can write it.
func TestIsExecutableFileRefusesOtherWritable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, mode := range []os.FileMode{0o777, 0o775, 0o757} {
		writable := filepath.Join(dir, fmt.Sprintf("shared-%o", mode))
		if err := os.WriteFile(writable, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(writable, mode); err != nil {
			t.Skipf("cannot relax the mode: %v", err)
		}
		if isExecutableFile(writable) {
			t.Errorf("isExecutableFile(%q) = true for mode %o, want false", writable, mode)
		}
		if got := egomatRefusalReason(writable); !strings.Contains(got, "rewrite") {
			t.Errorf("egomatRefusalReason(mode %o) = %q, want a reason about rewriting", mode, got)
		}
	}
}

// The window says why it did not run a binary, so the user can fix it.
func TestEgomatRefusalReasonNamesTheReason(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := egomatRefusalReason(plain); !strings.Contains(got, "not executable") {
		t.Errorf("egomatRefusalReason() = %q, want a reason about the mode", got)
	}
	if got := egomatRefusalReason(filepath.Join(dir, "missing")); got == "" {
		t.Error("egomatRefusalReason() = \"\" for a missing file")
	}
}

// The child must not inherit the variables that run code inside it, and
// the window's own settings must still reach it.
func TestChildEnvDropsInjectionVariables(t *testing.T) {
	t.Setenv("LD_PRELOAD", "/tmp/evil.so")
	t.Setenv("LD_AUDIT", "/tmp/evil.so")
	t.Setenv("BASH_ENV", "/tmp/evil.sh")
	t.Setenv("ENV", "/tmp/evil.sh")
	t.Setenv("IFS", ":")
	t.Setenv("CDPATH", "/tmp")
	t.Setenv("EGOMAT_UI", "dialog")
	t.Setenv("KEEPME", "yes")

	env := childEnv()
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if injectedEnv[name] {
			t.Errorf("child environment kept %q", name)
		}
	}
	if !slices.Contains(env, "KEEPME=yes") {
		t.Error("child environment dropped an ordinary variable")
	}
	// The window's own settings come last, so they win over the parent's.
	want := []string{"NO_COLOR=1", "EGOMAT_UI=none", "EGOMAT_PROGRESS=off"}
	for _, kv := range want {
		found := false
		for _, got := range env {
			if got == kv {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("child environment is missing %q", kv)
		}
	}
	if env[len(env)-1] != "EGOMAT_PROGRESS=off" {
		t.Errorf("window settings are not last in the child environment: %q", env[len(env)-1])
	}
}

// The same, seen from the child: a fake egomat reports the variables it
// was given, and none of them may have reached it.
func TestRunJobChildDoesNotInheritInjectionVariables(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-egomat")
	content := "#!/usr/bin/env bash\n" +
		"echo \"preload=${LD_PRELOAD-unset}\"\n" +
		"echo \"bashenv=${BASH_ENV-unset}\"\n" +
		"echo \"ui=${EGOMAT_UI-unset}\"\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LD_PRELOAD", "/tmp/evil.so")
	t.Setenv("BASH_ENV", "/tmp/evil.sh")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	j := &job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp"}
	var got []string
	if err := runJob(ctx, script, j, func(s string) { got = append(got, s) }, nil); err != nil {
		t.Fatalf("runJob() error = %v", err)
	}
	for _, line := range got {
		if strings.Contains(line, "/tmp/evil") {
			t.Errorf("child environment leaked: %q", line)
		}
	}
	if !slices.Contains(got, "preload=unset") || !slices.Contains(got, "bashenv=unset") {
		t.Errorf("child did not report the stripped variables as unset: %v", got)
	}
	if !slices.Contains(got, "ui=none") {
		t.Errorf("child did not receive the window's own EGOMAT_UI=none: %v", got)
	}
}

// A batch holds a folder when one of its inputs is a directory; that is
// what makes the CLI walk it.
func TestJobHasFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "a.png")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if (&job{files: []string{file}}).hasFolder() {
		t.Error("hasFolder() = true for a batch of plain files")
	}
	if !(&job{files: []string{file, dir}}).hasFolder() {
		t.Error("hasFolder() = false for a batch holding a folder")
	}
	if (&job{files: []string{filepath.Join(dir, "gone")}}).hasFolder() {
		t.Error("hasFolder() = true for a path that does not exist")
	}
}

// A folder is never expanded by the window: it travels to the CLI as one
// input, and the CLI walks it with its own rules. The window only decides
// what may be added to the list.
func TestAddInputKeepsFoldersWhole(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sub := filepath.Join(dir, "album")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"b.png", "a.JPG", ".hidden.png", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub.png"), 0o755); err != nil {
		t.Fatal(err)
	}

	g := &gui{}
	if !g.addInput(dir) {
		t.Fatal("addInput refused a folder")
	}
	if !g.addInput(filepath.Join(dir, "b.png")) {
		t.Fatal("addInput refused an image file")
	}
	// The name is a hint, not a decision: egomat reads the content, so a
	// file that is not named like an image is still a candidate.
	if !g.addInput(filepath.Join(dir, "notes.txt")) {
		t.Error("addInput refused a file because of its extension")
	}
	if g.addInput(filepath.Join(dir, "missing.png")) {
		t.Error("addInput accepted a path that does not exist")
	}
	if g.addInput(filepath.Join(dir, "b.png")) {
		t.Error("addInput accepted the same file twice")
	}

	// The folder is one entry, not the files it holds: the CLI walks it.
	want := []string{dir, filepath.Join(dir, "b.png"), filepath.Join(dir, "notes.txt")}
	if !reflect.DeepEqual(g.files, want) {
		t.Errorf("g.files = %v, want %v", g.files, want)
	}
	if !g.isFolder(0) {
		t.Error("isFolder(0) = false for a folder entry")
	}
	if g.isFolder(1) {
		t.Error("isFolder(1) = true for a file entry")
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

func TestJobArgsDryRun(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		job  job
		want []string
	}{
		{
			name: "convert plan leads with --dry-run before other options",
			job: job{
				action: "convert", files: []string{"/tmp/a.png"},
				format: "webp", quality: 80, dryRun: true,
			},
			want: []string{"convert", "--dry-run", "-f", "webp", "-q", "80", "--", "/tmp/a.png"},
		},
		{
			name: "optimize plan with backup and conflict policy",
			job: job{
				action: "optimize", files: []string{"/tmp/a.jpg"},
				level: "light", backup: true, onConflict: "skip", dryRun: true,
			},
			want: []string{"optimize", "--dry-run", "-l", "light", "--backup", "--on-conflict", "skip", "--", "/tmp/a.jpg"},
		},
		{
			name: "resize plan keeps geometry and files positional",
			job: job{
				action: "resize", files: []string{"/tmp/-dash.png"},
				geometry: "1920", dryRun: true,
			},
			want: []string{"resize", "--dry-run", "1920", "--", "/tmp/-dash.png"},
		},
		{
			name: "no dry-run flag without the toggle",
			job: job{
				action: "convert", files: []string{"/tmp/a.png"}, format: "png",
				dryRun: false,
			},
			want: []string{"convert", "-f", "png", "--", "/tmp/a.png"},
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

func TestJobArgsFailFast(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		job  job
		want []string
	}{
		{
			name: "convert fail-fast before the -- separator",
			job: job{
				action: "convert", files: []string{"/tmp/a.png"},
				format: "webp", failFast: true,
			},
			want: []string{"convert", "-f", "webp", "--fail-fast", "--", "/tmp/a.png"},
		},
		{
			name: "optimize fail-fast with level and backup",
			job: job{
				action: "optimize", files: []string{"/tmp/a.jpg"},
				level: "aggressive", backup: true, failFast: true,
			},
			want: []string{"optimize", "-l", "aggressive", "--backup", "--fail-fast", "--", "/tmp/a.jpg"},
		},
		{
			name: "resize fail-fast keeps leading-dash file names positional",
			job: job{
				action: "resize", files: []string{"/tmp/-dash.png"},
				geometry: "1920", failFast: true,
			},
			want: []string{"resize", "1920", "--fail-fast", "--", "/tmp/-dash.png"},
		},
		{
			name: "fail-fast combines with dry-run and conflict policy",
			job: job{
				action: "convert", files: []string{"/tmp/a.png"},
				format: "avif", dryRun: true, onConflict: "skip", failFast: true,
			},
			want: []string{"convert", "--dry-run", "-f", "avif", "--on-conflict", "skip", "--fail-fast", "--", "/tmp/a.png"},
		},
		{
			name: "unchecked keeps the CLI's attempt-every-input default",
			job: job{
				action: "optimize", files: []string{"/tmp/a.jpg"}, failFast: false,
			},
			want: []string{"optimize", "--", "/tmp/a.jpg"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.job.args(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("args() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestJobArgsPlanNeverAsks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		job  job
		want []string
	}{
		{
			name: "a plan passes skip for ask so it needs no terminal or dialog",
			job: job{
				action: "convert", files: []string{"/tmp/a.png"}, format: "webp",
				onConflict: "ask", dryRun: true,
			},
			want: []string{"convert", "--dry-run", "-f", "webp", "--on-conflict", "skip", "--", "/tmp/a.png"},
		},
		{
			name: "the same job once actually run asks",
			job: job{
				action: "convert", files: []string{"/tmp/a.png"}, format: "webp",
				onConflict: "ask",
			},
			want: []string{"convert", "-f", "webp", "--on-conflict", "ask", "--", "/tmp/a.png"},
		},
		{
			name: "a concrete policy is planned as itself",
			job: job{
				action: "optimize", files: []string{"/tmp/a.jpg"}, onConflict: "overwrite", dryRun: true,
			},
			want: []string{"optimize", "--dry-run", "--on-conflict", "overwrite", "--", "/tmp/a.jpg"},
		},
		{
			name: "the rename default still emits no flag",
			job: job{
				action: "resize", files: []string{"/tmp/a.jpg"}, geometry: "1920", onConflict: "rename", dryRun: true,
			},
			want: []string{"resize", "--dry-run", "1920", "--", "/tmp/a.jpg"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.job.args(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("args() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestJobArgsDirectoryInputsUseRecursive(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	nested := filepath.Join(dir, "album")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "-dash.png")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "gone")
	// A hostile name stays positional next to the flag and the separator.
	dashDir := filepath.Join(dir, "--recursive")
	if err := os.Mkdir(dashDir, 0o755); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		job  job
		want []string
	}{
		{
			name: "a dropped folder is walked by the CLI, with the flag before --",
			job: job{
				action: "convert", files: []string{file, nested}, format: "webp",
			},
			want: []string{"convert", "-f", "webp", "--recursive", "--", file, nested},
		},
		{
			name: "optimize keeps its options before the separator",
			job: job{
				action: "optimize", files: []string{nested}, level: "light", dryRun: true,
			},
			want: []string{"optimize", "--dry-run", "-l", "light", "--recursive", "--", nested},
		},
		{
			name: "plain files never grow the flag",
			job: job{
				action: "resize", files: []string{file}, geometry: "800",
			},
			want: []string{"resize", "800", "--", file},
		},
		{
			name: "a missing path is not a folder",
			job: job{
				action: "convert", files: []string{missing}, format: "png",
			},
			want: []string{"convert", "-f", "png", "--", missing},
		},
		{
			name: "a folder named like the flag stays a positional input",
			job: job{
				action: "convert", files: []string{dashDir}, format: "png",
			},
			want: []string{"convert", "-f", "png", "--recursive", "--", dashDir},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.job.args(); !reflect.DeepEqual(got, tt.want) {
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
	err := runJob(ctx, "/nonexistent/egomat", j, func(s string) { lines = append(lines, s) }, nil)
	if err == nil {
		t.Fatal("runJob() error = nil, want failure for missing binary")
	}
	if strings.Contains(strings.Join(lines, "\n"), "converted") {
		t.Errorf("runJob() emitted success text: %v", lines)
	}
}

func TestRunJobCancelledBeforeStartIsNormalized(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	j := &job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp"}
	err := runJob(ctx, "/nonexistent/egomat", j, nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("runJob() error = %v, want context.Canceled", err)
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
		}, nil)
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
		}, nil)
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
	}, nil); err != nil {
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

func TestJobValidateConflictPolicy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		onConflict  string
		wantProblem string
	}{
		{name: "empty keeps the CLI default", onConflict: "", wantProblem: ""},
		{name: "rename accepted", onConflict: "rename", wantProblem: ""},
		{name: "skip accepted", onConflict: "skip", wantProblem: ""},
		{name: "overwrite accepted", onConflict: "overwrite", wantProblem: ""},
		{name: "ask accepted", onConflict: "ask", wantProblem: ""},
		{name: "unknown policy refused", onConflict: "delete", wantProblem: "conflict policy must be one of: rename, skip, overwrite, ask"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			j := &job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp", onConflict: tt.onConflict}
			if got := j.validate(); got != tt.wantProblem {
				t.Errorf("validate() = %q, want %q", got, tt.wantProblem)
			}
		})
	}
}

func TestJobConflictArgs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		job  job
		want []string
	}{
		{
			name: "rename default omits the flag",
			job:  job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp", onConflict: "rename"},
			want: []string{"convert", "-f", "webp", "--", "/tmp/a.png"},
		},
		{
			name: "skip passed before --",
			job:  job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp", onConflict: "skip"},
			want: []string{"convert", "-f", "webp", "--on-conflict", "skip", "--", "/tmp/a.png"},
		},
		{
			name: "optimize overwrite before files",
			job:  job{action: "optimize", files: []string{"/tmp/a.jpg"}, onConflict: "overwrite"},
			want: []string{"optimize", "--on-conflict", "overwrite", "--", "/tmp/a.jpg"},
		},
		{
			name: "resize ask before leading-dash file names",
			job:  job{action: "resize", files: []string{"/tmp/-dash.png"}, geometry: "1920", onConflict: "ask"},
			want: []string{"resize", "1920", "--on-conflict", "ask", "--", "/tmp/-dash.png"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.job.args(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("args() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConflictPromptName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain prompt", in: "egomat: photo.webp exists. [r]ename (default), [o]verwrite, [s]kip: ", want: "photo.webp"},
		{name: "name with spaces", in: "egomat: my photo-1.webp exists. [r]ename (default), [o]verwrite, [s]kip: ", want: "my photo-1.webp"},
		{name: "name containing the word exists", in: "egomat: exists.webp exists. [r]ename (default), [o]verwrite, [s]kip: ", want: "exists.webp"},
		{name: "partial prompt is not yet a prompt", in: "egomat: photo.webp exists. [r]ename (d", want: ""},
		{name: "log line without the prompt tail", in: "egomat: converted photo.webp", want: ""},
		{name: "empty name", in: "egomat:  exists. [r]ename (default), [o]verwrite, [s]kip: ", want: ""},
		{name: "empty pending", in: "", want: ""},
		// The CLI prints the base name through sanitize_display, so a
		// stripped control character or a collapsed separator must not hide
		// the prompt: an unanswered prompt blocks the child forever.
		{name: "name with figure space already stripped", in: "egomat: ux.webp exists. [r]ename (default), [o]verwrite, [s]kip: ", want: "ux.webp"},
		{name: "name with tab already stripped", in: "egomat: ab.webp exists. [r]ename (default), [o]verwrite, [s]kip: ", want: "ab.webp"},
		{name: "name with an escape left in", in: "egomat: a\x1bb.webp exists. [r]ename (default), [o]verwrite, [s]kip: ", want: "ab.webp"},
		// A prefix the window does not expect is still a prompt: it must be
		// answered, or the child would wait on its read until cancellation.
		{name: "no egomat prefix", in: "other: a.webp exists. [r]ename (default), [o]verwrite, [s]kip: ", want: "a.webp"},
		{name: "name holding a colon", in: "egomat: b: a.webp exists. [r]ename (default), [o]verwrite, [s]kip: ", want: "b: a.webp"},
		{name: "prompt tail without a name", in: "egomat:  exists. [r]ename (default), [o]verwrite, [s]kip:  ", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := conflictPromptName(tt.in); got != tt.want {
				t.Errorf("conflictPromptName(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestConflictPromptNameThroughLineWriter(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "piped stderr prompt without carriage return",
			input: "egomat: ux.webp exists. [r]ename (default), [o]verwrite, [s]kip: ",
			want:  "ux.webp",
		},
		{
			name:  "prompt split across writes",
			input: "egomat: photo.webp ex",
			want:  "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var seen []string
			w := &lineWriter{emit: func(string) {}, onPending: func(p string) { seen = append(seen, p) }}
			if _, err := w.Write([]byte(tt.input)); err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, p := range seen {
				if name := conflictPromptName(p); name != "" {
					got = name
				}
			}
			if got != tt.want {
				t.Errorf("pending prompt %q -> %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestRunJobAnswersPromptWhoseNameCarriesControlCharacters(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// The name is printed exactly as the CLI's sanitize_display leaves it,
	// while the output on disk keeps its U+202F figure space and tab.
	script, err := conflictAskScript(dir, []string{"ux.webp", "ab.webp"})
	if err != nil {
		t.Fatal(err)
	}
	answers := make(chan string, 2)
	answers <- "rename"
	answers <- "overwrite"

	var mu sync.Mutex
	var lines []string
	j := &job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp", onConflict: "ask"}
	done := make(chan error, 1)
	go func() {
		done <- runJob(context.Background(), script, j, func(line string) {
			mu.Lock()
			lines = append(lines, line)
			mu.Unlock()
		}, func(string) string { return <-answers })
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runJob() error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runJob() hung on prompt names the CLI sanitized")
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"decided ux.webp: rename", "decided ab.webp: overwrite"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected %q, got: %v", want, lines)
		}
	}
}

// conflictAskScript fakes egomat's interactive conflict prompt: it needs a
// terminal on stdin exactly like the real conflict_ask does, prints the
// prompt on stderr, and echoes the decision it received.
func conflictAskScript(dir string, asks []string) (string, error) {
	script := filepath.Join(dir, "fake-egomat")
	var b strings.Builder
	b.WriteString("#!/usr/bin/env bash\n")
	b.WriteString("if [ ! -t 0 ]; then echo 'stdin is not a terminal' >&2; exit 3; fi\n")
	b.WriteString("ask() {\n")
	b.WriteString("  printf 'egomat: %s exists. [r]ename (default), [o]verwrite, [s]kip: ' \"$1\" >&2\n")
	b.WriteString("  IFS= read -r ans || ans=skip\n")
	b.WriteString("  case $ans in o*) ans=overwrite;; s*) ans=skip;; *) ans=rename;; esac\n")
	b.WriteString("  echo \"decided $1: $ans\" >&2\n")
	b.WriteString("}\n")
	for _, name := range asks {
		b.WriteString("ask " + "'" + strings.ReplaceAll(name, "'", "'\\''") + "'\n")
	}
	b.WriteString("echo done\n")
	if err := os.WriteFile(script, []byte(b.String()), 0o755); err != nil {
		return "", err
	}
	return script, nil
}

func TestRunJobConflictAskAnswersThroughPTY(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script, err := conflictAskScript(dir, []string{"out-a.webp", "out-b.webp"})
	if err != nil {
		t.Fatal(err)
	}

	answers := make(chan string, 2)
	answers <- "overwrite"
	answers <- "skip"

	var mu sync.Mutex
	var lines []string
	j := &job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp", onConflict: "ask"}
	done := make(chan error, 1)
	go func() {
		done <- runJob(context.Background(), script, j, func(line string) {
			mu.Lock()
			lines = append(lines, line)
			mu.Unlock()
		}, func(string) string { return <-answers })
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runJob() error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runJob() hung waiting for conflict answers")
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "decided out-a.webp: overwrite") {
		t.Errorf("expected the first conflict answered overwrite, got: %v", lines)
	}
	if !strings.Contains(joined, "decided out-b.webp: skip") {
		t.Errorf("expected the second conflict answered skip, got: %v", lines)
	}
}

func TestRunJobConflictAskWithoutAskerSkips(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script, err := conflictAskScript(dir, []string{"out.webp"})
	if err != nil {
		t.Fatal(err)
	}

	var lines []string
	j := &job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp", onConflict: "ask"}
	done := make(chan error, 1)
	go func() {
		done <- runJob(context.Background(), script, j, func(line string) { lines = append(lines, line) }, nil)
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runJob() error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runJob() hung without an asker; want an automatic skip like the CLI's EOF behaviour")
	}
	if !strings.Contains(strings.Join(lines, "\n"), "decided out.webp: skip") {
		t.Errorf("expected the conflict answered skip without an asker, got: %v", lines)
	}
}

func TestRunJobConflictAskUnexpectedAnswerSkips(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script, err := conflictAskScript(dir, []string{"out.webp"})
	if err != nil {
		t.Fatal(err)
	}

	var lines []string
	j := &job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp", onConflict: "ask"}
	done := make(chan error, 1)
	go func() {
		done <- runJob(context.Background(), script, j, func(line string) { lines = append(lines, line) },
			func(string) string { return "delete everything" })
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runJob() error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runJob() hung on an unexpected conflict answer")
	}
	if !strings.Contains(strings.Join(lines, "\n"), "decided out.webp: skip") {
		t.Errorf("expected an unexpected answer to fall back to skip, got: %v", lines)
	}
}

func TestRunJobConflictAskIsCancellable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script, err := conflictAskScript(dir, []string{"out.webp"})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	prompted := make(chan struct{})
	release := make(chan struct{})
	j := &job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp", onConflict: "ask"}
	done := make(chan error, 1)
	go func() {
		done <- runJob(ctx, script, j, nil, func(string) string {
			select {
			case prompted <- struct{}{}:
			default:
			}
			<-release
			return "skip"
		})
	}()

	select {
	case <-prompted:
	case <-time.After(5 * time.Second):
		t.Fatal("conflict prompt was never detected")
	}
	start := time.Now()
	cancel()
	close(release)

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runJob() error = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Errorf("runJob() took %v to cancel during a pending conflict prompt", elapsed)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runJob() hung after cancellation during a pending conflict prompt")
	}
}

func TestRunJobNeverGivesATTYWithoutConflictAsk(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-egomat")
	content := "#!/usr/bin/env bash\n" +
		"if [ -t 0 ]; then echo tty >&2; else echo notty >&2; fi\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}

	for _, policy := range []string{"", "rename", "skip", "overwrite"} {
		j := &job{action: "convert", files: []string{"/tmp/a.png"}, format: "webp", onConflict: policy}
		var lines []string
		if err := runJob(context.Background(), script, j, func(line string) { lines = append(lines, line) }, nil); err != nil {
			t.Fatalf("runJob() error = %v (policy %q)", err, policy)
		}
		if !slices.Contains(lines, "notty") {
			t.Errorf("policy %q: expected no terminal on the child's stdin, got: %v", policy, lines)
		}
	}
}
