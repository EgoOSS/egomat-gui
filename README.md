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

## Tests

```sh
go test ./...
go vet ./...
```

## License

MIT. See [LICENSE](LICENSE).
