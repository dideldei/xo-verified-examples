import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { createHash } from 'node:crypto';
import http from 'node:http';
import net from 'node:net';
import os from 'node:os';
import { performance } from 'node:perf_hooks';
import { setTimeout as sleep } from 'node:timers/promises';
import { resolve } from 'node:path';

const lineMax = 64 * 1024;
const bodyMax = 8 * 1024 * 1024;
const empty = { count: 0, services: [] };
const invalid = line => ({ error: 'invalid_record', line });
const limit = { error: 'limit_exceeded' };
const busy = { error: 'busy' };
const event = (service, duration_ms) => JSON.stringify({ service, duration_ms });
const summary = (service, count, sum_ms, max_ms) => ({
  count, services: [{ service, count, sum_ms, max_ms }],
});

function request(port, body, { chunked = false, health = false, raw = false } = {}) {
  return new Promise((resolve, reject) => {
    const req = http.request({
      host: '127.0.0.1', port, agent: false,
      method: health ? 'GET' : 'POST',
      path: health ? '/healthz' : '/v1/summary',
      headers: health ? {} : chunked
        ? { 'Transfer-Encoding': 'chunked' }
        : { 'Content-Length': Buffer.byteLength(body) },
    }, res => {
      const chunks = [];
      res.on('data', chunk => chunks.push(chunk));
      res.on('error', reject);
      res.on('end', () => {
        try {
          const bytes = Buffer.concat(chunks);
          resolve([res.statusCode, health ? null : raw ? bytes : JSON.parse(bytes)]);
        } catch (error) {
          reject(error);
        }
      });
    });
    req.setTimeout(8000, () => req.destroy(new Error('HTTP timeout')));
    req.on('error', reject);
    if (chunked) writeChunks(req, body, 0);
    else req.end(health ? undefined : body);
  });
}

function writeChunks(req, body, offset) {
  while (offset < body.length) {
    const next = offset + 16381;
    if (!req.write(body.subarray(offset, next))) {
      req.once('drain', () => writeChunks(req, body, next));
      return;
    }
    offset = next;
  }
  req.end();
}

async function unusedPort() {
  const listener = net.createServer();
  await new Promise((ready, reject) => {
    listener.once('error', reject);
    listener.listen(0, '127.0.0.1', ready);
  });
  const { port } = listener.address();
  await new Promise(ready => listener.close(ready));
  return port;
}

async function withServer(executable, run) {
  const port = await unusedPort();
  const child = spawn(resolve(executable), ['--listen', `127.0.0.1:${port}`],
    { windowsHide: true, stdio: ['ignore', 'pipe', 'pipe'] });
  let diagnostics = '';
  let spawnError;
  child.on('error', error => { spawnError = error; });
  const closed = new Promise(ready => child.once('close', ready));
  for (const stream of [child.stdout, child.stderr]) {
    stream?.on('data', bytes => { diagnostics = (diagnostics + bytes).slice(-4000); });
  }
  try {
    const deadline = performance.now() + 10000;
    while (performance.now() < deadline) {
      if (spawnError) throw spawnError;
      if (child.exitCode !== null) throw new Error(`Exited with ${child.exitCode}`);
      const [status] = await request(port, '', { health: true }).catch(() => []);
      if (status === 200) return await run(port);
      await sleep(50);
    }
    throw new Error('Health endpoint did not become ready');
  } catch (error) {
    throw new Error(`${error.message}\nServer output: ${diagnostics}`, { cause: error });
  } finally {
    if (child.pid && child.exitCode === null) child.kill();
    await closed;
  }
}

function paddedLine(size) {
  const record = event('api', 2);
  return Buffer.from(record.padEnd(size));
}

function exactBody() {
  const row = Buffer.concat([paddedLine(lineMax - 2), Buffer.from('\r\n')]);
  return Buffer.concat(Array.from({ length: 128 }, () => row), bodyMax);
}

function holdRequest(port) {
  return new Promise((resolve, reject) => {
    const socket = net.createConnection(port, '127.0.0.1');
    let response = '';
    socket.on('error', reject);
    socket.on('data', bytes => { response += bytes; });
    socket.once('connect', () => {
      const row = event('held', 1) + '\n';
      socket.write('POST /v1/summary HTTP/1.1\r\nHost: localhost\r\n' +
        'Transfer-Encoding: chunked\r\n\r\n' +
        row.length.toString(16) + '\r\n' + row + '\r\n', () => {
        resolve({ socket, response: () => response });
      });
    });
  });
}

async function overload(port) {
  const held = [];
  try {
    for (let i = 0; i < 4; i++) held.push(await holdRequest(port));
    await sleep(150);
    assert.deepEqual(await request(port, ''), [503, busy]);
    assert.equal((await request(port, '', { health: true }))[0], 200);
    for (const connection of held) assert.equal(connection.response(), '');
    held[0].socket.destroy();
    const deadline = performance.now() + 3000;
    let reply;
    do {
      reply = await request(port, event('released', 3));
      if (reply[0] !== 503) break;
      assert.deepEqual(reply, [503, busy]);
      await sleep(30);
    } while (performance.now() < deadline);
    assert.deepEqual(reply, [200, summary('released', 1, 3, 3)]);
    for (const connection of held.slice(1)) assert.equal(connection.response(), '');
  } finally {
    for (const { socket } of held) socket.destroy();
  }
}

async function acceptance(port) {
  const exact = exactBody();
  const over = Buffer.concat([exact, Buffer.from('\n')]);
  const agg = Buffer.from(
    '{"service":"é","duration_ms":7,"extra":{"fields":[true]}}\r\n' +
    event('𐀀', 86400000) + '\n\n' + event('api', 20) + '\r\n' +
    event('', 0) + '\n' + event('api', 7));
  const checks = [];
  const add = (name, body, status, json, options) => {
    checks.push([name, async () => assert.deepEqual(
      await request(port, body, options), [status, json])]);
  };
  add('empty', '', 200, empty);
  add('blank LF and CRLF', '\n\r\n\n', 200, empty);
  add('aggregation, UTF-8 order, mixed endings, final EOF', agg, 200, {
    count: 5, services: [
      ...summary('api', 2, 27, 20).services, ...summary('é', 1, 7, 7).services,
      ...summary('', 1, 0, 0).services, ...summary('𐀀', 1, 86400000, 86400000).services,
    ],
  });
  add('physical line number, no partial result', event('api', 2) + '\n\n\r\n{}\n{}',
    400, invalid(4));
  add('invalid UTF-8 in ignored field', Buffer.concat([
    Buffer.from('\n{"service":"api","duration_ms":0,"ignored":"'), Buffer.from([0xc3, 0x28]),
    Buffer.from('"}\r\n'),
  ]), 400, invalid(2));
  for (const [name, record] of Object.entries({
    'malformed JSON': '{"service":', 'non-object': '[]', 'missing service': '{"duration_ms":1}',
    'empty service': event('', 1), 'non-string service': event(1, 1),
    'missing duration': '{"service":"api"}', 'string duration': event('api', '1'),
    'fractional duration': event('api', 1.25), 'negative duration': event('api', -1),
    'out-of-range duration': event('api', 86400001), 'null duration': event('api', null),
    'trailing JSON': event('api', 0) + '{}',
  })) add(name, record, 400, invalid(1));
  for (const [name, ending] of [['LF', '\n'], ['CRLF', '\r\n'], ['EOF', '']]) {
    add(`line exactly 64 KiB (${name})`, Buffer.concat([
      paddedLine(lineMax), Buffer.from(ending),
    ]), 200, summary('api', 1, 2, 2));
    add(`line over 64 KiB (${name})`, Buffer.concat([
      paddedLine(lineMax + 1), Buffer.from(ending),
    ]), 413, limit);
  }
  add('body exactly 8 MiB with length', exact, 200, summary('api', 128, 256, 2));
  add('body over 8 MiB with length', over, 413, limit);
  add('chunked aggregation', agg, 200, {
    count: 5, services: [
      ...summary('api', 2, 27, 20).services, ...summary('é', 1, 7, 7).services,
      ...summary('', 1, 0, 0).services, ...summary('𐀀', 1, 86400000, 86400000).services,
    ],
  }, { chunked: true });
  add('body exactly 8 MiB chunked', exact, 200, summary('api', 128, 256, 2), { chunked: true });
  add('body over 8 MiB chunked', over, 413, limit, { chunked: true });
  checks.push(['four open summaries, busy, health, release after abort', () => overload(port)]);
  const results = [];
  for (const [name, check] of checks) {
    try {
      await check();
      results.push({ name, pass: true });
    } catch (error) {
      results.push({ name, pass: false, error: error.message });
    }
  }
  return results;
}

const median = values => {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 ? sorted[middle] : (sorted[middle - 1] + sorted[middle]) / 2;
};

async function benchmark(executables) {
  const records = 131072;
  const duration = 27;
  const body = Buffer.from((event('api', duration) + '\n').repeat(records));
  const expected = summary('api', records, records * duration, duration);
  const warmup = 3;
  const repetitions = 9;
  const rounds = [];
  // Alternate process order across rounds. Only one measured process runs at a time.
  for (let round = 0; round < 2; round++) {
    const order = round === 0 ? executables : [...executables].reverse();
    for (const executable of order) {
      const result = await withServer(executable, async port => {
        const measurements = {};
        for (const parallel of round === 0 ? [1, 4] : [4, 1]) {
          const times = [];
          for (let i = -warmup; i < repetitions; i++) {
            const start = performance.now();
            const replies = await Promise.all(Array.from({ length: parallel },
              () => request(port, body, { raw: true })));
            const elapsed = performance.now() - start;
            for (const [status, bytes] of replies) {
              assert.equal(status, 200);
              assert.deepEqual(JSON.parse(bytes), expected);
            }
            if (i >= 0) times.push(elapsed);
          }
          measurements[parallel] = times;
        }
        return measurements;
      });
      rounds.push({ round: round + 1, executable, result });
    }
  }
  return {
    platform: { os: os.version(), release: os.release(), arch: os.arch(),
      cpu: os.cpus()[0]?.model, logicalCpuCount: os.cpus().length, node: process.version },
    workload: { records, bytes: body.length, sha256: createHash('sha256').update(body).digest('hex'),
      warmupPerRound: warmup, measurementsPerRound: repetitions, duration,
      timing: 'milliseconds per complete HTTP batch over loopback, fresh connections' },
    rounds,
    aggregates: executables.map(executable => ({
      executable,
      cases: [1, 4].map(parallel => {
        const samples = rounds.filter(row => row.executable === executable)
          .flatMap(row => row.result[parallel]);
        const medianMs = median(samples);
        return { parallel, medianMs, madMs: median(samples.map(x => Math.abs(x - medianMs))),
          minMs: Math.min(...samples), maxMs: Math.max(...samples), samples: samples.length };
      }),
    })),
  };
}

const [mode, ...executables] = process.argv.slice(2);
if (!['test', 'bench'].includes(mode) || executables.length === 0) {
  console.error('Usage: node http.mjs test|bench <server.exe> [<server.exe> ...]');
  process.exitCode = 2;
} else if (mode === 'test') {
  const results = [];
  for (const executable of executables) {
    try {
      results.push({ executable, checks: await withServer(executable, acceptance) });
    } catch (error) {
      results.push({ executable, checks: [{ name: 'process startup', pass: false, error: error.message }] });
    }
  }
  console.log(JSON.stringify(results, null, 2));
  if (results.some(result => result.checks.some(check => !check.pass))) process.exitCode = 1;
} else {
  console.log(JSON.stringify(await benchmark(executables), null, 2));
}
