# Streaming NDJSON summary

[main.xo](main.xo) serves `GET /healthz` and `POST /v1/summary`. It reads UTF-8 NDJSON in bounded chunks, validates records, aggregates integer durations by service, and limits concurrent uploads. [acceptance.mjs](acceptance.mjs) exercises the real HTTP process, including chunked input, physical error lines, byte limits, Unicode ordering and cancellation.

From this directory in PowerShell, with Xo 0.58.0 and Node.js 26 available on PATH:

```powershell
xo check .
xo build --release --ci -o ndjson-summary.exe .
node acceptance.mjs test ./ndjson-summary.exe
```

For manual use, launch `./ndjson-summary.exe --listen 127.0.0.1:8080`.
