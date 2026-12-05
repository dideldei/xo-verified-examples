# Windows terminal log explorer in Xo

`logview.exe --file events.ndjson` opens existing logs and follows appended events. The application keeps the newest 10,000 valid records, validates UTF-8 and RFC 3339 timestamps, and skips malformed or oversized lines. It provides text and minimum-level filters, selection, and a detail view. The Windows executable needs no Xo, Clang, WSL or network connection at runtime.

Use the arrow keys and PageUp/PageDown to navigate. End returns to live follow. Press `/` to edit the text filter and Enter to apply it or Esc to cancel. Keys 1–4 change the minimum level. Enter opens the selected message, Esc closes it, and `q` or Ctrl+C exits.

## Build and run

The verified build uses PowerShell 7, Xo 0.58.0 for Windows amd64, and the WSL distribution named `Ubuntu` running Ubuntu 24.04. The build downloads and extracts pinned Clang/LLD 18.1.3 and MinGW-w64 packages into the project's `.toolchain` directory. Run from this example directory with `xo.exe` on PATH, or pass its absolute path as `-Xo`.

```powershell
.\build.ps1 -PrepareWslClang -Test
.\logview.exe --file .\sample.ndjson
```

For subsequent builds with the packages already available, run `.\build.ps1 -UseWslClang -Test`. The build script copies the toolchain's standard library into `.toolchain` and removes the Xo 0.58.0 startup call that changes the console output code page. The example uses `WriteConsoleW` for Unicode output. The installed Xo distribution stays intact.

## Source and verification

- [main.xo](main.xo) interleaves input, incremental file reading, and rendering in one event loop.
- [model.xo](model.xo) implements bounded line parsing, validation, retention, filtering, and selection.
- [view.xo](view.xo) handles rendering, terminal control-character escaping, and cell widths.
- [console.c](console.c) is the Win32 binding used from Xo. It handles wide Unicode input/output, terminal size, and console mode restoration.
- [main_test.xo](main_test.xo) contains the native tests. [acceptance/](acceptance/) contains the Windows ConPTY harness written in Go.

From the example directory, run the terminal acceptance tests with Go 1.27.3 and Windows ConPTY:

```powershell
Push-Location acceptance
try {
  go build -o suite.exe .
  .\suite.exe accept ..\logview.exe ..\acceptance-local\conpty
  .\suite.exe edges ..\logview.exe ..\acceptance-local\edges
} finally {
  Pop-Location
}
```

The harness checks the visible terminal grid, input, resize, filtering, retention, escaping, exit and restart behavior. It records console modes and code pages before and after the application runs. It writes raw VT transcripts for inspection with a hex or escaped-text viewer.

The published source was rebuilt on Windows amd64 with the prepared WSL toolchain. The build passed `xo check`, all four native Xo tests, all 11 ConPTY cases, and the separate RFC 3339/JSON edge check.
