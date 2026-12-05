# Verified Xo examples

Small, runnable examples for people and coding models learning the Xo programming language. Each example includes its original Xo source, a pinned toolchain version, and a black-box suite that starts the compiled executable and checks the public interface.

| Example | What it demonstrates | Verification |
|---|---|---|
| [Streaming NDJSON summary](examples/ndjson-summary/) | HTTP body streaming, strict UTF-8 and numeric validation, bounded parsing, admission control | 29 HTTP checks |
| [SQLite event store](examples/sqlite-event-store/) | SQLite WAL/FULL, immediate write transactions, idempotency, snapshot pagination, process recovery | 9 HTTP test groups |

Both examples were built and tested with [Xo 0.58.0](https://github.com/xo-lang/xo/releases/tag/v0.58.0) on Windows amd64. Node.js 26 runs the acceptance suites. The examples describe the operating constraints observed on that toolchain. The [MIT license](LICENSE) covers the repository's example code and documentation.
