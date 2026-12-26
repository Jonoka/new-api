import assert from 'node:assert/strict';
import https from 'node:https';
import { readFileSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
import { setTimeout as sleep } from 'node:timers/promises';
import { query, wav, ordinarySpeech } from './muse-audio-fixture.mjs';

const origin = (port) => 'http://127.0.0.1:' + port;
const base = origin(38001);
const auth = (who) => ({ Authorization: 'Bearer sk-dwallet' + who });
const waitFor = async (check, description) => {
  const deadline = Date.now() + 50000;
  do {
    if (await check()) return;
    await sleep(600);
  } while (Date.now() < deadline);
  throw new Error('timeout ' + description);
};
const calls = { muse: 0, dictate: 0, speech: 0, polls: 0 };
const failures = [];
const completion = (id) => ({
  id,
  object: 'audio.task',
  type: 'transcription',
  status: 'completed',
  metadata: { language: 'zh', duration: 0 },
  data: [
    {
      kind: 'text',
      text: 'secret-',
      metadata: { segments: [{ id: 0, start: 0, end: 1, text: 'secret-' }] },
    },
    {
      kind: 'text',
      text: 'result',
      metadata: { words: [{ start: 1, end: 2, word: 'result' }] },
    },
  ],
});
const gateway = https.createServer(
  {
    cert: readFileSync(process.env.RUNNER_TEMP + '/muse-test.crt'),
    key: readFileSync(process.env.RUNNER_TEMP + '/muse-test.key'),
  },
  async (req, res) => {
    try {
      assert.equal(req.headers.authorization, 'Bearer d-ci-gateway');
      assert.equal(req.headers['idempotency-key'], undefined);
      assert.equal(req.headers.cookie, undefined);
      const chunks = [];
      for await (const chunk of req) chunks.push(chunk);
      const raw = Buffer.concat(chunks);
      res.setHeader('Content-Type', 'application/json');
      if (req.method === 'POST' && req.url === '/v1/audio/transcriptions') {
        const form = await new Response(raw, {
          headers: { 'Content-Type': req.headers['content-type'] },
        }).formData();
        assert.equal(form.get('model'), 'muse-asr');
        assert.equal(form.get('temperature'), '0');
        assert.equal(form.get('async'), 'true');
        assert.equal(form.get('language'), 'zh');
        assert.equal(form.get('file').name, 'audio.wav');
        assert.ok(
          Buffer.from(await form.get('file').arrayBuffer()).equals(wav()),
        );
        if (form.get('prompt') === 'muse') {
          assert.equal(++calls.muse, 1);
          assert.equal(
            query(
              "SELECT count(*) FROM task_submissions WHERE model_name='d-wallet-muse' AND state='transferred' AND accepted_quota=2000",
            ),
            '1',
          );
          res.writeHead(504, {
            'X-Cangyuan-Task-Id': 'remote-muse',
            'Retry-After': '30',
          });
          res.end(
            JSON.stringify({
              id: 'remote-muse',
              object: 'audio.task',
              type: 'transcription',
              status: 'in_progress',
            }),
          );
        } else {
          assert.equal(form.get('prompt'), 'dictate');
          res.end(
            JSON.stringify(completion('remote-dictate-' + ++calls.dictate)),
          );
        }
        return;
      }
      if (req.method === 'GET' && req.url === '/v1/audio/tasks/remote-muse') {
        if (++calls.polls === 1) {
          res.writeHead(429, { 'Retry-After': '45' });
          res.end(JSON.stringify({ error: { message: 'private diagnostic' } }));
        } else res.end(JSON.stringify(completion('remote-muse')));
        return;
      }
      if (req.method === 'POST' && req.url === '/v1/audio/speech') {
        const data = JSON.parse(raw);
        assert.equal(data.model, 'muse-tts');
        assert.equal(data.async, true);
        assert.equal(data.voice, 'aria');
        assert.equal(data.response_format, 'wav');
        calls.speech++;
        if (data.input === 'bound') {
          res.writeHead(202, { 'Retry-After': '90' });
          res.end(
            JSON.stringify({
              id: 'remote-bound',
              object: 'audio.task',
              type: 'speech',
              status: 'queued',
            }),
          );
          return;
        }
        if (data.input === 'uncertain') {
          req.socket.destroy();
          return;
        }
        if (data.input === 'reject') {
          res.writeHead(429);
          res.end(JSON.stringify({ error: { message: 'private diagnostic' } }));
          return;
        }
        res.end(
          JSON.stringify({
            id: 'remote-speech',
            object: 'audio.task',
            type: 'speech',
            status: 'failed',
            error: { message: 'private diagnostic' },
          }),
        );
        return;
      }
      throw new Error('unexpected provider path');
    } catch (error) {
      failures.push(error.message);
      res.writeHead(500);
      res.end('{}');
    }
  },
);

async function postASR(port, who, format, key, status = 200, prompt = who) {
  const form = new FormData();
  form.set('model', 'd-wallet-' + who);
  form.set('language', 'zh');
  form.set('prompt', prompt);
  form.set('temperature', '0');
  form.set('async', String(who === 'muse'));
  form.set('response_format', format);
  form.set(
    'file',
    new Blob([wav()], { type: 'audio/wav' }),
    'private-name.wav',
  );
  const response = await fetch(origin(port) + '/v1/audio/transcriptions', {
    method: 'POST',
    headers: { ...auth(who), 'Idempotency-Key': key, Cookie: 'fixture=local' },
    body: form,
    signal: AbortSignal.timeout(20000),
  });
  assert.equal(response.status, status, 'ASR response ' + who + ' ' + format);
  const body = await response.text();
  assert.doesNotMatch(
    body,
    /private diagnostic|private-name|remote-muse|remote-dictate/,
  );
  return status === 200 && format !== 'text' ? JSON.parse(body) : body;
}
async function readTask(id, who = 'muse', status = 200) {
  const response = await fetch(base + '/v1/audio/tasks/' + id, {
    headers: auth(who),
    signal: AbortSignal.timeout(10000),
  });
  assert.equal(response.status, status, 'task read for ' + who);
  const body = await response.text();
  assert.doesNotMatch(
    body,
    /remote-muse|remote-speech|private diagnostic|private-name/,
  );
  if (status === 200) return JSON.parse(body);
}
async function speech(input, expected = 200) {
  const response = await fetch(base + '/v1/audio/speech', {
    method: 'POST',
    headers: {
      ...auth('speech'),
      'Content-Type': 'application/json',
      'Idempotency-Key': input,
    },
    body: JSON.stringify({
      model: 'd-wallet-speech',
      input,
      voice: 'aria',
      response_format: 'wav',
      async: input !== 'uncertain',
    }),
    signal: AbortSignal.timeout(15000),
  });
  assert.equal(response.status, expected);
  const body = await response.text();
  assert.doesNotMatch(body, /private diagnostic|remote-speech|d-ci-gateway/);
  const result = JSON.parse(body);
  assert.match(result.id, /^task_[A-Za-z0-9]+$/);
  if (expected === 504)
    assert.equal(response.headers.get('X-Cangyuan-Task-Id'), result.id);
  return result;
}

await new Promise((resolve, reject) => {
  gateway.once('error', reject);
  gateway.listen(38443, '127.0.0.2', resolve);
});
try {
  await ordinarySpeech();
  const submit = (port) => postASR(port, 'muse', 'verbose_json', 'unique');
  const [first, second] = await Promise.all([submit(38001), submit(38002)]);
  assert.match(first.id, /^task_[A-Za-z0-9]+$/);
  assert.equal(first.id, second.id);
  assert.equal(calls.muse, 1);
  await postASR(38002, 'muse', 'verbose_json', 'unique', 409, 'changed');
  await postASR(38002, 'muse', 'verbose_json', 'new', 401);
  await readTask(first.id, 'second', 404);
  await readTask(first.id, 'speech', 404);
  await readTask('task_legacy_video', 'ordinary', 404);
  assert.equal((await readTask(first.id)).id, first.id);
  const dispatch = " FROM media_dispatches WHERE provider_id='remote-muse'";
  assert.equal(
    query('SELECT count(*)' + dispatch + ' AND next_poll >= created_at+30'),
    '1',
  );
  const due = () =>
    query(
      "UPDATE media_dispatches SET next_poll=1 WHERE provider_id='remote-muse'",
    );
  query("UPDATE channels SET key='rotated-fixture' WHERE name='d-wallet-muse'");
  due();
  await waitFor(
    () => query('SELECT failures' + dispatch) === '1',
    'credential mismatch',
  );
  assert.equal(calls.polls, 0);
  query("UPDATE channels SET key='d-ci-gateway' WHERE name='d-wallet-muse'");
  due();
  await waitFor(
    () => query('SELECT failures' + dispatch) === '2',
    '429 backoff',
  );
  assert.equal(calls.polls, 1);
  assert.equal(
    query(
      'SELECT count(*)' +
        dispatch +
        ' AND next_poll > extract(epoch from now())+35',
    ),
    '1',
  );
  for (const input of ['failed', 'reject']) {
    const failed = await speech(input);
    assert.equal(failed.status, 'failed');
    assert.equal((await speech(input)).id, failed.id);
  }
  const unknown = await speech('uncertain', 504);
  const bound = await speech('bound');
  assert.equal(bound.status, 'queued');
  const boundRow = Number(
    query(
      "SELECT task_row_id FROM media_dispatches WHERE provider_id='remote-bound'",
    ),
  );
  assert.ok(Number.isSafeInteger(boundRow) && boundRow > 0);
  query("UPDATE channels SET key='lost-fixture' WHERE name='d-wallet-speech'");
  query(
    'UPDATE media_dispatches SET next_poll=1 WHERE task_row_id=' + boundRow,
  );
  await waitFor(
    () =>
      query(
        'SELECT failures FROM media_dispatches WHERE task_row_id=' + boundRow,
      ) === '1',
    'lost speech credential',
  );
  assert.equal(
    query("SELECT quota FROM users WHERE username='d-wallet-speech'"),
    '8000',
  );
  execFileSync('docker', ['kill', 'newapi-batch-d-a', 'newapi-batch-d-b']);
  due();
  execFileSync('docker', ['start', 'newapi-batch-d-a', 'newapi-batch-d-b']);
  for (const port of [38001, 38002])
    await waitFor(async () => {
      try {
        return (await fetch(origin(port) + '/api/status')).ok;
      } catch {
        return false;
      }
    }, 'restart');
  await waitFor(
    async () => (await readTask(first.id)).status === 'completed',
    'audio poll after restart',
  );
  const recovered = await submit(38002);
  const operator = query(
    "SELECT id,access_token FROM users WHERE username='d-video-operator'",
  ).split('|');
  const confirm = async (payload, status) => {
    const result = await fetch(base + '/api/task/cangyuan/reconcile', {
      method: 'POST',
      headers: {
        Authorization: 'Bearer ' + operator[1],
        'New-Api-User': operator[0],
        'Content-Type': 'application/json',
      },
      body: JSON.stringify(payload),
      signal: AbortSignal.timeout(10000),
    });
    assert.equal(result.status, status);
    assert.equal((await result.json()).success, status === 200);
  };
  const failedBound = {
    audio: true,
    task_id: bound.id,
    task_row_id: boundRow,
    provider_id: 'remote-bound',
    confirmed_failed: true,
    confirmed_unbilled: true,
  };
  assert.equal((await readTask(bound.id, 'speech')).status, 'queued');
  await confirm(failedBound, 409);
  query(
    'UPDATE media_dispatches SET created_at=created_at-180 WHERE task_row_id=' +
      boundRow,
  );
  await confirm({ ...failedBound, task_id: first.id }, 409);
  await confirm({ ...failedBound, task_row_id: boundRow + 1 }, 409);
  await confirm({ ...failedBound, provider_id: 'other' }, 409);
  await confirm(
    { ...failedBound, audio: false, confirmed_unbilled: false },
    409,
  );
  await confirm({ ...failedBound, confirmed_unbilled: false }, 409);
  await confirm({ ...failedBound, confirmed_rejected: true }, 409);
  await confirm(
    { ...failedBound, confirmed_result_url: 'https://files.test/fake' },
    409,
  );
  assert.equal(
    query("SELECT quota FROM users WHERE username='d-wallet-speech'"),
    '8000',
  );
  await confirm(failedBound, 200);
  await confirm(failedBound, 200);
  assert.equal((await readTask(bound.id, 'speech')).status, 'failed');
  assert.equal((await speech('bound')).id, bound.id);
  assert.equal(calls.speech, 4);
  assert.equal(
    query("SELECT quota FROM users WHERE username='d-wallet-speech'"),
    '10000',
  );
  assert.equal(
    query(
      'SELECT d.next_poll,a.money_applied,a.decision_quota FROM media_dispatches d JOIN task_accountings a ON a.task_row_id=d.task_row_id WHERE d.task_row_id=' +
        boundRow,
    ),
    '0|t|0',
  );
  console.log(
    'PASS MuseBoundFailureAfterRestart: lost credentials held, root matched order, one refund and retired lease',
  );
  assert.equal(recovered.id, first.id);
  assert.equal(
    recovered.data.map((item) => item.text).join(''),
    'secret-result',
  );
  assert.equal(calls.muse, 1);
  assert.equal(calls.polls, 2);
  assert.equal(
    query(
      "SELECT u.quota,u.used_quota,u.request_count,t.remain_quota,t.used_quota,c.used_quota FROM users u JOIN tokens t ON t.user_id=u.id JOIN channels c ON c.name=t.name WHERE t.name='d-wallet-muse'",
    ),
    '10000|2000|1|0|2000|2000',
  );
  console.log(
    'PASS MuseRedisTwoReplicas: concurrent multipart replay, owner and exhausted token, credential pause, 429 and restart',
  );
  for (const format of ['text', 'json', 'verbose_json']) {
    const body = await postASR(38001, 'dictate', format, format);
    assert.equal(format === 'text' ? body : body.text, 'secret-result');
    if (format === 'verbose_json') {
      assert.equal(body.duration, 0);
      assert.equal(body.segments[0].id, 0);
      assert.equal(body.words[0].word, 'result');
    }
    assert.deepEqual(await postASR(38002, 'dictate', format, format), body);
  }
  assert.equal(calls.dictate, 3);
  assert.equal(
    query(
      "SELECT quota,request_count FROM users WHERE username='d-wallet-dictate'",
    ),
    '6000|3',
  );
  console.log(
    'PASS MuseSynchronousASR: text, JSON, verbose timestamps, multipart zero and replay',
  );
  assert.equal((await speech('uncertain', 504)).id, unknown.id);
  assert.equal(calls.speech, 4);
  const row = Number(
    query("SELECT id FROM tasks WHERE task_id='" + unknown.id + "'"),
  );
  assert.ok(Number.isSafeInteger(row) && row > 0);
  query(
    'UPDATE media_dispatches SET created_at=created_at-180 WHERE task_row_id=' +
      row,
  );
  await confirm(
    {
      audio: true,
      task_id: unknown.id,
      task_row_id: row,
      confirmed_rejected: true,
    },
    200,
  );
  await waitFor(
    async () => (await readTask(unknown.id, 'speech')).status === 'failed',
    'confirmed rejection refund',
  );
  assert.equal(
    query(
      "SELECT quota,used_quota,request_count FROM users WHERE username='d-wallet-speech'",
    ),
    '12000|0|4',
  );
  assert.equal(
    query(
      "SELECT remain_quota,used_quota FROM tokens WHERE name='d-wallet-speech'",
    ),
    '12000|0',
  );
  assert.equal(
    query("SELECT used_quota FROM channels WHERE name='d-wallet-speech'"),
    '0',
  );
  await waitFor(
    () =>
      query(
        "SELECT count(*) FROM logs WHERE model_name='d-wallet-speech' AND ABS(quota)=2000",
      ) === '8',
    'four charges and refunds',
  );
  assert.equal(
    query(
      "SELECT count(*) FROM logs WHERE model_name IN ('d-wallet-muse','d-wallet-speech','d-wallet-dictate') AND (content||other) LIKE ANY (ARRAY['%secret-result%','%private-name%','%remote-muse%','%d-ci-gateway%'])",
    ),
    '0',
  );
  assert.equal(
    query(
      "SELECT count(*) FROM tasks WHERE platform='cangyuan_audio' AND data IS NOT NULL",
    ),
    '0',
  );
  assert.deepEqual(failures, []);
  console.log(
    'PASS MuseSpeechFailures: failed, rejected and unknown submissions refunded once, isolated logs and ordinary speech',
  );
} finally {
  gateway.closeAllConnections();
  await new Promise((resolve) => gateway.close(resolve));
}
