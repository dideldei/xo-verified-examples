import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import http from 'node:http';
import net from 'node:net';
import os from 'node:os';
import { join, resolve } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';

const lineMax = 16 * 1024;
const bodyMax = 1024 * 1024;
const limited = [413, { error: 'limit_exceeded' }];
const invalid = line => [400, { error: 'invalid_record', line }];
const event = (service, duration_ms) => JSON.stringify({ service, duration_ms });
const receipt = (id, count, status = 201) => [status, { batch_id: id, count }];
const aggregate = (service, count, sum_ms, max_ms) => ({ service, count, sum_ms, max_ms });
const page = (snapshot, services, next_after = null) => [200, { snapshot, services, next_after }];
const conflict = [409, { error: 'idempotency_conflict' }];

function request(port, path, { key, body, chunked, agent } = {}) {
  const headers = {};
  if (key !== undefined) headers['Idempotency-Key'] = key;
  if (body !== undefined) {
    body = Buffer.from(body);
    if (chunked) headers['Transfer-Encoding'] = 'chunked';
    else headers['Content-Length'] = body.length;
  }
  return new Promise((done, fail) => {
    const req = http.request({
      host: '127.0.0.1', port, path, headers, agent: agent ?? false,
      method: body === undefined ? 'GET' : 'POST',
    }, res => {
      const chunks = [];
      res.on('data', chunk => chunks.push(chunk));
      res.on('error', fail);
      res.on('end', () => {
        try {
          done([res.statusCode, path === '/healthz' ? null : JSON.parse(Buffer.concat(chunks))]);
        } catch (error) {
          fail(new Error(`HTTP ${res.statusCode}, ${path}: ${Buffer.concat(chunks).toString().slice(0, 300)}`, { cause: error }));
        }
      });
    });
    req.on('error', fail);
    req.setTimeout(8000, () => req.destroy(new Error(`HTTP timeout: ${path}`)));
    if (!chunked) req.end(body);
    else {
      async function send() {
        for (let start = 0; start < body.length && !req.destroyed; start += 8191) {
          if (!req.write(body.subarray(start, start + 8191))) {
            await new Promise(ready => {
              const resume = () => {
                req.off('drain', resume);
                req.off('close', resume);
                ready();
              };
              req.once('drain', resume);
              req.once('close', resume);
            });
          }
        }
        req.end();
      }
      send().catch(fail);
    }
  });
}

async function unusedPort() {
  const listener = net.createServer();
  await new Promise((done, fail) => {
    listener.once('error', fail);
    listener.listen(0, '127.0.0.1', done);
  });
  const { port } = listener.address();
  await new Promise(done => listener.close(done));
  return port;
}

async function start(executable, db) {
  const port = await unusedPort();
  const child = spawn(resolve(executable), ['--listen', `127.0.0.1:${port}`, '--db', db],
    { windowsHide: true, stdio: ['ignore', 'pipe', 'pipe'] });
  let diagnostics = '';
  let spawnError;
  const closed = new Promise(done => child.once('close', done));
  child.on('error', error => { spawnError = error; });
  for (const stream of [child.stdout, child.stderr]) {
    stream.on('data', bytes => { diagnostics = (diagnostics + bytes).slice(-6000); });
  }
  async function stop() {
    if (child.exitCode === null && child.signalCode === null) child.kill('SIGKILL');
    await closed;
  }
  try {
    for (let attempt = 0; attempt < 200; attempt++) {
      if (spawnError) throw spawnError;
      if (child.exitCode !== null || child.signalCode !== null) throw new Error(`Exit ${child.exitCode}/${child.signalCode}`);
      const [status] = await request(port, '/healthz').catch(() => []);
      if (status === 200) break;
      if (attempt === 199) throw new Error('Health timeout');
      await sleep(50);
    }
  } catch (error) {
    await stop();
    throw new Error(`${error.message}\n${diagnostics}`, { cause: error });
  }
  return {
    port, stop, diagnostics: () => diagnostics,
    post: (key, body, options) => request(port, '/v1/batches', { key, body, ...options }),
    summary: (query = '', options) => request(port, '/v1/summary' + query, options),
  };
}

async function check(promise, expected, input) {
  assert.deepEqual(await promise, expected, input);
}

function created(response, count, previous, input) {
  const id = response[1]?.batch_id;
  assert.ok(Number.isSafeInteger(id) && id > previous,
    `${input}: expected a batch ID above ${previous}, received ${JSON.stringify(response)}`);
  assert.deepEqual(response, receipt(id, count), input);
  return id;
}

async function newBatch(promise, count, previous, input) {
  return created(await promise, count, previous, input);
}

function paddedLine(size) {
  return event('bulk', 1).padEnd(size, ' ');
}

async function validation({ post, summary }) {
  await check(summary(), page(0, []), 'empty database');
  for (const key of [undefined, '', 'contains space', 'a'.repeat(65), 'ä', 'a/b']) {
    await check(post(key, event('api', 0)), [400, { error: 'invalid_key' }], `key ${JSON.stringify(key)}`);
  }
  await check(post('empty', '\n\r\n'), [400, { error: 'empty_batch' }], 'only empty physical lines');
  for (const [label, body] of [
    ['negative', event('api', -1)], ['above max', event('api', 86400001)],
    ['fraction notation', '{"service":"api","duration_ms":1.0}'],
    ['exponent notation', '{"service":"api","duration_ms":1e0}'],
    ['quoted number', event('api', '1')], ['missing duration', '{"service":"api"}'],
    ['empty service', event('', 1)], ['missing service', '{"duration_ms":1}'],
    ['129 UTF-8 bytes', event('é'.repeat(64) + 'x', 1)], ['array', '[]'],
    ['whitespace-only physical line', '  '], ['trailing token', event('api', 1) + '{}'],
    ['invalid UTF-8 in ignored field', Buffer.concat([Buffer.from('{"service":"api","duration_ms":1,"ignore":"'), Buffer.from([255]), Buffer.from('"}')])],
  ]) {
    await check(post('invalid', body), invalid(1), label);
  }
  await check(post('line-number', '\n' + event('api', 2) + '\r\n\r\ninvalid\ninvalid'), invalid(4), 'first invalid physical line');
  const key = 'A0._-'.padEnd(64, 'z');
  const body = '\n' + event('é'.repeat(64), 86400000) + '\r\n\r\n' + '{"service":"api","duration_ms":0,"ignored":[true]}';
  const first = await newBatch(post(key, body, { chunked: true }), 2, 0, '64 key bytes, 128 service bytes, min/max durations and mixed line endings');
  await check(post(key, body), receipt(first, 2, 200), 'transfer framing absent from replay identity');
  await check(post(key, body + '\n'), conflict, 'trailing newline changes byte identity');
  await check(post('line-over', paddedLine(lineMax + 1)), limited, 'line is 16 KiB plus one');
  const line = await newBatch(post('line-at', paddedLine(lineMax) + '\r\n'), 1, first, 'CRLF excluded from 16 KiB limit');
  const count = (event('bulk', 1) + '\n').repeat(1000);
  await check(post('count-over', count + event('bulk', 1)), limited, '1001 valid records');
  const counted = await newBatch(post('count-at', count), 1000, line, '1000 valid records');
  const lines = (paddedLine(lineMax - 1) + '\n').repeat(64);
  assert.equal(Buffer.byteLength(lines), bodyMax);
  await check(post('body-over-fixed', lines + '\n'), limited, 'Content-Length body is 1 MiB plus one');
  await check(post('body-over-chunked', lines + '\n', { chunked: true }), limited, 'Chunked body is 1 MiB plus one');
  const last = await newBatch(post('body-at', lines, { chunked: true }), 64, counted, 'Chunked body is exactly 1 MiB');
  await check(summary(), page(last, [aggregate('api', 1, 0, 0), aggregate('bulk', 1065, 1065, 1), aggregate('é'.repeat(64), 1, 86400000, 86400000)]), 'persisted limits and aggregates');
  for (const query of ['?limit=0', '?limit=101', '?limit=x', '?limit=1.0', '?limit=', '?snapshot=-1', `?snapshot=${last + 1}`, '?snapshot=1.5', '?snapshot=', '?snapshot=9999999999999999999999']) {
    await check(summary(query), [400, { error: 'invalid_query' }], query);
  }
  await check(summary('?limit=100&snapshot=0'), page(0, []), 'explicit initial snapshot');
}

async function atomic({ post, summary }) {
  const body = event('prefix', 17) + '\n' + event('second', 3);
  await check(post('reusable', event('prefix', 17) + '\nerror'), invalid(2), 'valid prefix followed by an invalid line');
  await check(summary(), page(0, []), 'invalid batch leaves snapshot and events untouched');
  const id = await newBatch(post('reusable', body), 2, 0, 'reuse key after invalid body');
  await check(summary(), page(id, [aggregate('prefix', 1, 17, 17), aggregate('second', 1, 3, 3)]), 'corrected batch committed');
}

async function concurrent({ post, summary }) {
  const identical = await Promise.all(Array.from({ length: 8 }, () => post('same', event('same', 9))));
  const sorted = identical.sort(([a], [b]) => b - a);
  const id = created(sorted[0], 1, 0, 'one of the identical bodies must win');
  assert.deepEqual(sorted, [receipt(id, 1), ...Array(7).fill(receipt(id, 1, 200))], 'eight identical concurrent requests');
  const bodies = Array.from({ length: 8 }, (_, index) => event('distinct', index + 10) + '\n' + event('distinct', 1));
  const different = await Promise.all(bodies.map(body => post('contested', body)));
  const winner = different.findIndex(([status]) => status === 201);
  assert.notEqual(winner, -1, 'one of the different bodies must win');
  const contested = created(different[winner], 2, id, 'winning contested body');
  assert.deepEqual(different, bodies.map((_, index) => index === winner ? receipt(contested, 2) : conflict), 'exactly one new batch for eight different bodies');
  const expected = page(contested, [aggregate('distinct', 2, winner + 11, winner + 10), aggregate('same', 1, 9, 9)]);
  await check(summary(), expected, 'only winner and one identical batch stored');
  return expected;
}

async function openUpload(port, key, body) {
  const socket = net.createConnection({ host: '127.0.0.1', port });
  const observed = { bytes: 0 };
  socket.on('data', bytes => { observed.bytes += bytes.length; });
  socket.on('error', error => { observed.error = error.code; });
  await new Promise((done, fail) => {
    socket.once('connect', done);
    socket.once('error', fail);
  });
  const finished = new Promise(done => socket.once('close', done));
  const chunk = Buffer.from(body);
  const headers = `POST /v1/batches HTTP/1.1\r\nHost: 127.0.0.1\r\nIdempotency-Key: ${key}\r\nTransfer-Encoding: chunked\r\n\r\n${chunk.length.toString(16)}\r\n`;
  const write = data => new Promise((done, fail) => socket.write(data, error => error ? fail(error) : done()));
  await write(Buffer.concat([Buffer.from(headers), chunk, Buffer.from('\r\n')]));
  return { socket, observed, finished, finish: () => write('0\r\n\r\n') };
}

async function slow({ port, post, summary }) {
  const upload = await openUpload(port, 'aborted', event('aborted', 40) + '\n');
  let id;
  try {
    await sleep(150);
    assert.equal(upload.observed.bytes, 0, 'open upload must not have a response');
    id = await newBatch(post('other', event('other', 2)), 1, 0, 'another client imports while first remains incomplete');
    await check(summary(), page(id, [aggregate('other', 1, 2, 2)]), 'read while first upload remains incomplete');
    assert.equal(upload.observed.bytes, 0, 'first upload remained unacknowledged throughout');
  } finally {
    upload.socket.destroy();
    await upload.finished;
  }
  await check(summary(), page(id, [aggregate('other', 1, 2, 2)]), 'no abandoned event');
  await newBatch(post('aborted', event('recovered', 3)), 1, id, 'abandoned upload did not reserve its key');
}

async function pagination({ post, summary }) {
  const names = ['😀', '\uE000', 'é', 'e\u0301', 'e', 'Z'];
  const aggregates = names.toReversed().map(name => aggregate(name, 1, 3, 3));
  const snapshot = await newBatch(post('initial', names.map(name => event(name, 3)).join('\n')), 6, 0, 'non-ASCII service corpus');
  await check(summary('?limit=2'), page(snapshot, aggregates.slice(0, 2), 'e'), 'first page UTF-8 order');
  const latest = await newBatch(post('later', event('é', 7) + '\n' + event('a', 2)), 2, snapshot, 'insert between pages');
  await check(summary(`?snapshot=${snapshot}&limit=2&after=e`), page(snapshot, aggregates.slice(2, 4), 'é'), 'second page at old snapshot');
  await check(summary(`?snapshot=${snapshot}&limit=2&after=%C3%A9`), page(snapshot, aggregates.slice(4)), 'last page at old snapshot orders U+E000 before U+1F600');
  const fresh = [aggregates[0], aggregate('a', 1, 2, 2), ...aggregates.slice(1)];
  fresh[4] = aggregate('é', 2, 10, 7);
  await check(summary(), page(latest, fresh), 'latest sees both intervening changes');
  return page(snapshot, aggregates);
}

const cases = {
  validation: async (startCase) => validation(await startCase()),
  negativeZero: async (startCase) => {
    const { post, summary } = await startCase();
    const id = await newBatch(post('zero', '{"service":"zero","duration_ms":-0}'), 1, 0, 'JSON integer -0 has value 0');
    await check(summary(), page(id, [aggregate('zero', 1, 0, 0)]), 'negative zero stored as zero');
  },
  ignoredNumber: async (startCase) => {
    const { post, summary } = await startCase();
    const id = await newBatch(post('ignored', '{"service":"api","duration_ms":4,"ignored":{"huge":1e9999}}'), 1, 0, 'syntactically valid out-of-range number in ignored field');
    await check(summary(), page(id, [aggregate('api', 1, 4, 4)]), 'ignored numeric magnitude did not affect import');
  },
  embeddedNul: async (startCase) => {
    const { post, summary } = await startCase();
    const id = await newBatch(post('nul', [event('\0', 1), event('a', 2), event('a\0', 3), event('a\0z', 4)].join('\n')), 4, 0, 'NUL is a UTF-8 byte in a nonempty JSON string');
    await check(summary(), page(id, [aggregate('\0', 1, 1, 1), aggregate('a', 1, 2, 2), aggregate('a\0', 1, 3, 3), aggregate('a\0z', 1, 4, 4)]), 'distinct services sorted by UTF-8 octets including NUL');
    await check(summary(`?snapshot=${id}&after=a%00`), page(id, [aggregate('a\0z', 1, 4, 4)]), 'exclusive cursor with encoded NUL');
  },
  atomic: async (startCase) => atomic(await startCase()),
  concurrent: async (startCase, restart) => {
    const expected = await concurrent(await startCase());
    await check((await restart()).summary(), expected, 'same race outcome persisted across restart');
  },
  slow: async (startCase) => slow(await startCase()),
  pagination: async (startCase, restart) => {
    const expected = await pagination(await startCase());
    await check((await restart()).summary(`?snapshot=${expected[1].snapshot}`), expected, 'old Unicode snapshot survives restart');
  },
  recovery: async (startCase, restart) => {
    let server = await startCase();
    const first = event('confirmed', 7);
    const confirmed = await newBatch(server.post('confirmed', first), 1, 0, 'complete HTTP confirmation before forced stop');
    server = await restart();
    const initial = page(confirmed, [aggregate('confirmed', 1, 7, 7)]);
    await check(server.summary(), initial, 'confirmed commit survives forced stop');
    await check(server.post('confirmed', first), receipt(confirmed, 1, 200), 'confirmed replay after restart');
    const pending = (event('pending', 2) + '\n').repeat(1000);
    const upload = await openUpload(server.port, 'pending', pending);
    try {
      await upload.finish();
      assert.equal(upload.observed.bytes, 0, 'no response bytes observed before kill');
      await server.stop();
    } finally {
      upload.socket.destroy();
      await upload.finished;
    }
    server = await restart();
    const complete = id => page(id, [aggregate('confirmed', 1, 7, 7), aggregate('pending', 1000, 2000, 2)]);
    const recovered = await server.summary();
    const recoveredId = recovered[1].snapshot;
    const present = Number.isSafeInteger(recoveredId) && recoveredId > confirmed;
    assert.deepEqual(recovered, present ? complete(recoveredId) : initial, 'unacknowledged batch must be complete or absent');
    let replayed = recoveredId;
    if (present) await check(server.post('pending', pending), receipt(replayed, 1000, 200), 'unacknowledged replay');
    else replayed = await newBatch(server.post('pending', pending), 1000, confirmed, 'unacknowledged replay');
    await check(server.post('pending', pending), receipt(replayed, 1000, 200), 'second replay');
    await check(server.summary(), complete(replayed), 'exactly one complete batch after replay');
    await check(server.summary(`?snapshot=${confirmed}`), initial, 'confirmed snapshot is still stable');
    return {
      confirmedStop: 'after complete 201 response was received and validated',
      unconfirmedStop: 'immediately after the TCP write callback for the terminating HTTP chunk, before the client observed any response bytes',
      responseBytesAfterKillIssued: upload.observed.bytes,
      unacknowledgedBatchAfterRestart: present ? 'complete' : 'absent',
    };
  },
};

async function acceptance(executable, directory) {
  const results = [];
  for (const [name, run] of Object.entries(cases)) {
    const db = join(directory, name + '.sqlite');
    let server;
    const startCase = async () => server = await start(executable, db);
    const restart = async () => {
      await server.stop();
      return startCase();
    };
    try {
      results.push({ name, ok: true, observation: await run(startCase, restart) });
    } catch (error) {
      results.push({ name, ok: false, error: error.message, diff: error.actual === undefined ? undefined : {
        expected: error.expected, actual: error.actual,
      }, diagnostics: server?.diagnostics() });
    } finally {
      await server?.stop();
    }
  }
  return results;
}

const profiles = [
  { name: 'write-1', clients: 1, perClient: 120, warm: 12, size: 32, seed: 0 },
  { name: 'write-8', clients: 8, perClient: 30, warm: 5, size: 32, seed: 0 },
  { name: 'replay-8', clients: 8, perClient: 30, warm: 5, size: 32, seed: 1 },
  { name: 'snapshot-and-writes', clients: 8, perClient: 32, warm: 8, size: 32, seed: 32 },
];

const median = values => {
  const sorted = values.toSorted((a, b) => a - b);
  const center = Math.floor(sorted.length / 2);
  return sorted.length % 2 ? sorted[center] : (sorted[center - 1] + sorted[center]) / 2;
};

function describe(values) {
  if (!values.length) return null;
  const center = median(values);
  const sorted = values.toSorted((a, b) => a - b);
  return {
    n: values.length,
    median: center,
    mad: median(values.map(value => Math.abs(value - center))),
    p95: values.length >= 100 ? sorted[Math.ceil(sorted.length * 0.95) - 1] : undefined,
  };
}

function makeWork(profile) {
  const reader = profile.seed === 32;
  const replay = profile.name === 'replay-8';
  const services = Array.from({ length: 64 }, (_, index) => `svc-${String(index).padStart(2, '0')}`);
  const batch = service => Buffer.from(Array.from({ length: profile.size }, (_, index) => event(service, index)).join('\n'));
  const seedBodies = reader
    ? Array.from({ length: profile.seed }, () => Buffer.from(services.map(service => event(service, 4)).join('\n')))
    : replay ? [batch('write')] : [];
  const writeBody = batch('write');
  const writeTotals = count => aggregate('write', count * profile.size, count * profile.size * (profile.size - 1) / 2, profile.size - 1);
  const expectedServices = services.map(service => aggregate(service, profile.seed, profile.seed * 4, 4));
  const write = key => ({ type: 'write', key, body: writeBody, count: profile.size });
  const read = (index, snapshot) => {
    const start = index % 8 * 8;
    const end = start + 8;
    const after = start ? '&after=' + services[start - 1] : '';
    return {
      type: 'read', path: `?snapshot=${snapshot}&limit=8${after}`,
      expected: page(snapshot, expectedServices.slice(start, end), services[end] ? services[end - 1] : null),
    };
  };
  const jobs = (prefix, length, snapshot) => {
    const clients = Array.from({ length: profile.clients }, (_, client) =>
      Array.from({ length }, (_, index) => {
        if (reader) return read(index, snapshot);
        if (replay) return { type: 'replay', key: 'seed-0', body: writeBody, expected: receipt(snapshot, profile.size, 200) };
        return write(`${prefix}-${client}-${index}`);
      }));
    if (reader) clients.push(Array.from({ length: length / 2 }, (_, index) => write(`${prefix}-writer-${index}`)));
    return clients;
  };
  const expectedSummary = (snapshot, writes) => reader
    ? page(snapshot, [...expectedServices, writeTotals(writes)])
    : page(snapshot, [writeTotals(profile.seed + writes)]);
  return { seedBodies, writeBody, jobs, expectedSummary };
}

async function load(server, workload) {
  const samples = [];
  const agents = workload.map(() => new http.Agent({ keepAlive: true, maxSockets: 1 }));
  const began = performance.now();
  try {
    await Promise.all(workload.map(async (jobs, client) => {
      const options = { agent: agents[client] };
      for (const job of jobs) {
        const started = performance.now();
        let response;
        let error;
        try {
          response = job.type === 'read'
            ? await server.summary(job.path, options)
            : await server.post(job.key, job.body, options);
          const elapsedMs = performance.now() - started;
          if (job.expected) assert.deepEqual(response, job.expected);
          else {
            const id = response[1]?.batch_id;
            assert.ok(Number.isSafeInteger(id) && id > 0, 'batch ID must be a positive safe integer');
            assert.deepEqual(response, receipt(id, job.count));
          }
          samples.push({ type: job.type, client, startOffsetMs: started - began, elapsedMs, id: response[1].batch_id });
          continue;
        } catch (failure) {
          error = failure.message;
        }
        samples.push({ type: job.type, client, startOffsetMs: started - began, elapsedMs: performance.now() - started, error, response, expected: job.expected });
      }
    }));
    return { wallMs: performance.now() - began, samples };
  } finally {
    for (const agent of agents) agent.destroy();
  }
}

function verifyWrites(samples, previous) {
  const ids = samples.filter(sample => sample.type === 'write' && !sample.error).map(sample => sample.id).sort((a, b) => a - b);
  assert.ok(ids.every((id, index) => id > (index ? ids[index - 1] : previous)), 'new IDs must be unique and exceed prior snapshot');
  return { count: ids.length, latest: ids.at(-1) ?? previous };
}

async function repetition(executable, profile, work, db, round) {
  const server = await start(executable, db);
  const result = { round };
  try {
    let seedSnapshot = 0;
    for (const [index, body] of work.seedBodies.entries()) {
      seedSnapshot = await newBatch(server.post(`seed-${index}`, body), profile.seed === 32 ? 64 : profile.size, seedSnapshot, 'untimed seed');
    }
    const warmJobs = work.jobs('warm', profile.warm, seedSnapshot);
    const timedJobs = work.jobs('timed', profile.perClient, seedSnapshot);
    const warm = await load(server, warmJobs);
    const warmFailures = warm.samples.filter(sample => sample.error);
    if (warmFailures.length) {
      result.warmFailures = warmFailures;
      throw new Error('Warm-up response failure');
    }
    const warmWrites = verifyWrites(warm.samples, seedSnapshot);
    await check(server.summary(), work.expectedSummary(warmWrites.latest, warmWrites.count), 'untimed post-warm-up state');
    const measured = await load(server, timedJobs);
    Object.assign(result, measured);
    const completedWrites = verifyWrites(measured.samples, warmWrites.latest);
    await check(server.summary(), work.expectedSummary(completedWrites.latest, warmWrites.count + completedWrites.count), 'untimed final state');
    if (profile.seed === 32) {
      const reads = measured.samples.filter(sample => sample.type === 'read');
      const writes = measured.samples.filter(sample => sample.type === 'write');
      const overlaps = (a, b) => a.startOffsetMs < b.startOffsetMs + b.elapsedMs && b.startOffsetMs < a.startOffsetMs + a.elapsedMs;
      result.overlap = { reads: reads.filter(read => writes.some(write => overlaps(read, write))).length,
        writes: writes.filter(write => reads.some(read => overlaps(read, write))).length };
      assert.ok(result.overlap.reads > 0 && result.overlap.writes > 0, 'read and write load must overlap');
    }
    result.ok = measured.samples.every(sample => !sample.error);
  } catch (error) {
    result.ok = false;
    result.error = error.message;
    result.expected = error.expected;
    result.actual = error.actual;
    result.diagnostics = server.diagnostics();
  } finally {
    await server.stop();
  }
  return result;
}

function summarize(rounds, profile) {
  const samples = rounds.flatMap(round => round.samples ?? []);
  const failures = samples.filter(sample => sample.error).length;
  const output = {
    rounds: rounds.length,
    validRounds: rounds.filter(round => round.ok).length,
    attempted: samples.length,
    errors: failures,
    errorRate: samples.length ? failures / samples.length : null,
    comparable: rounds.every(round => round.ok),
  };
  if (!output.comparable) return output;
  output.latencyMs = Object.fromEntries([...new Set(samples.map(sample => sample.type))].map(type =>
    [type, describe(samples.filter(sample => sample.type === type).map(sample => sample.elapsedMs))]));
  output.requestsPerSecond = describe(rounds.map(round => round.samples.length * 1000 / round.wallMs));
  output.byTypePerSecond = Object.fromEntries(Object.keys(output.latencyMs).map(type => [
    type, describe(rounds.map(round => round.samples.filter(sample => sample.type === type).length * 1000 / round.wallMs)),
  ]));
  if (output.byTypePerSecond.write) {
    output.eventsPerSecond = describe(rounds.map(round => round.samples.filter(sample => sample.type === 'write').length * profile.size * 1000 / round.wallMs));
  }
  return output;
}

async function benchmark(executables, directory) {
  const results = [];
  for (const profile of profiles) {
    const work = makeWork(profile);
    const runs = executables.map(executable => ({ executable, rounds: [] }));
    for (let round = 0; round < 6; round++) {
      const order = round % 2 ? runs.toReversed() : runs;
      for (const target of order) {
        const db = join(directory, `${profile.name}-${round}-${runs.indexOf(target)}.sqlite`);
        target.rounds.push(await repetition(target.executable, profile, work, db, round + 1));
      }
    }
    results.push({ ...profile, batchBytes: work.writeBody.length, seedEvents: work.seedBodies.length * (profile.seed === 32 ? 64 : profile.size),
      runs: runs.map(target => ({ ...target, summary: summarize(target.rounds, profile) })),
    });
  }
  return results;
}

const [mode, output, ...executables] = process.argv.slice(2);
if (!['test', 'bench'].includes(mode) || !output || !executables.length) {
  throw new Error('Usage: node http.mjs test|bench report.json executable [executable...]');
}
const machine = { platform: process.platform, arch: process.arch, release: os.release(),
  cpu: os.cpus()[0]?.model, logicalCpus: os.cpus().length, memoryBytes: os.totalmem(), node: process.version };
const directory = await mkdtemp(join(resolve(output, '..'), 'db-'));
try {
  let results;
  if (mode === 'test') {
    results = [];
    for (const [index, executable] of executables.entries()) {
      const isolated = join(directory, String(index));
      await mkdir(isolated);
      results.push({ executable, cases: await acceptance(executable, isolated) });
    }
    if (results.some(result => result.cases.some(test => !test.ok))) process.exitCode = 1;
  } else {
    results = await benchmark(executables, directory);
    if (results.some(profile => profile.runs.some(run => !run.summary.comparable))) process.exitCode = 1;
  }
  await writeFile(output, JSON.stringify({ timestamp: new Date().toISOString(), mode, machine, results }, null, 2) + '\n');
  console.log(output);
} finally {
  await rm(directory, { recursive: true, force: true, maxRetries: 3 });
}
