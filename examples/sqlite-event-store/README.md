# SQLite event store

[main.xo](main.xo) commits NDJSON batches atomically through `POST /v1/batches`. The unique idempotency key and the original request bytes are saved in the same transaction as the events. `GET /v1/summary` groups by service and paginates at an immutable snapshot. The application uses SQLite WAL with `synchronous=FULL`.

From this directory in PowerShell, with Xo 0.58.0 and Node.js 26 available on PATH:

```powershell
xo check .
xo build --release --ci -o service.exe .
node acceptance.mjs test acceptance-local.json ./service.exe
```

For manual use, launch `./service.exe --listen 127.0.0.1:8080 --db events.sqlite`.

[acceptance.mjs](acceptance.mjs) checks the real HTTP process, including numeric and byte limits, competing imports, an interrupted upload, stable Unicode pagination, and recovery after forced process termination.

This version uses a single SQLite pool with `max_idle=0`. Xo 0.58.0 can return a connection with an open transaction to its pool after a failed commit. Discarding the write connection protects this application. A separately tested configuration lets read-only queries reuse a dedicated pool while preserving that protection on writes.
