# egomat-gui

A small Go/Fyne window and system-tray companion for the
[egomat](https://github.com/EgoOSS/egomat) image converter.

The GUI delegates every image operation to the installed `egomat` command.
Install the CLI first, or place its executable next to `egomat-gui`.

## Build

Requires Go 1.23 or newer.

```sh
mkdir -p build
go build -o build/egomat-gui .
```

Run the application with:

```sh
./build/egomat-gui
```

You can pass image paths at startup. Use `--no-tray` to start without a
system-tray icon. The GUI remembers its last-used action and options.

### Conflict policy

The **Conflicts** selector maps one-to-one onto the CLI's
`--on-conflict` option: `rename` (the CLI's default, passed as no flag),
`skip`, `overwrite`, and `ask`. For `ask`, the window shows its own dialog
for every conflicting output file — rename to a unique name, overwrite,
skip this file, or skip every remaining conflict. The CLI never opens a
UI of its own: the window hands it a terminal-like stdin so its prompt
appears in the job's stderr, detects it, and answers it from the dialog.

### Plan (dry run)

The **Plan first (dry run)** toggle sits on its own row beneath the file
list, always visible. When it is checked, egomat runs with `--dry-run`:
it prints each planned input, output, operation, and conflict decision
in the log view and writes nothing. The status bar says so while the
plan runs and again when it finishes.

### Stop on first error

The **Stop on first error** checkbox sits beneath the dry-run toggle,
always visible. When it is checked, egomat runs with `--fail-fast` and
stops the batch after the first failed file; when it is left unchecked,
the CLI's own default applies and every input is attempted. Remembered
with the other options.

## Safety

The window delegates image work to `egomat` and adds only interaction. It
never runs a shell, always puts inputs after `--`, and starts every job in
its own process group. Cancelling, quitting, closing the window without a
tray, or the app being stopped by a signal or session logout signals that
group (SIGTERM, then SIGKILL after 2 s) and waits briefly for the CLI's own
traps to remove temporary files, so quitting does not orphan an encoder.

Output from the child is bounded twice: each line is capped at 16 KiB, and
the queue feeding the window is capped by line count and bytes. If a job
prints faster than the window can repaint, the dropped lines are reported in
the log instead of growing memory without limit. File names and child output
are stripped of C0/DEL/C1 control characters before they reach a label or
the log, so a hostile name cannot forge log lines or rewrite the display.

## Tests

```sh
go test ./...
go vet ./...
```

## License

MIT. See [LICENSE](LICENSE).
