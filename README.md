# egomat-gui

A small Go/Fyne window and system-tray companion for the
[egomat](https://github.com/alptekinege/egomat) image converter.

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

## Tests

```sh
go test ./...
go vet ./...
```

## License

MIT. See [LICENSE](LICENSE).
