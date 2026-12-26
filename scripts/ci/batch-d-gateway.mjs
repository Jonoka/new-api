import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { createHmac } from 'node:crypto';
import http from 'node:http';

assert.equal(process.env.GITHUB_ACTIONS, 'true');
const postgres = process.env.TEST_POSTGRES_CONTAINER;
assert.ok(postgres);
const calls = new Map();
const pending = [];
const failures = [];
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const query = (sql) => execFileSync('docker', ['exec', postgres, 'psql', '-XAt', '-v', 'ON_ERROR_STOP=1', '-U', 'postgres', '-d', 'newapi_candidate_smoke', '-c', sql], { encoding: 'utf8' }).trim();
const state = (name) => JSON.parse(query(`SELECT json_build_object(
  'wallet',(SELECT quota FROM users WHERE username='d-wallet-${name}'),
  'used',(SELECT used_quota FROM users WHERE username='d-wallet-${name}'),
  'requests',(SELECT request_count FROM users WHERE username='d-wallet-${name}'),
  'remain',(SELECT remain_quota FROM tokens WHERE name='d-wallet-${name}'),
  'tokenUsed',(SELECT used_quota FROM tokens WHERE name='d-wallet-${name}'),
  'channelUsed',(SELECT used_quota FROM channels WHERE name='d-wallet-${name}'))`));
const waitFor = async (check, description, timeout = 90000) => {
  const until = Date.now() + timeout;
  do { if (await check()) return; await sleep(1000); } while (Date.now() < until);
  throw new Error(`Timed out: ${description}`);
};
let videoPosts = 0;
let crashPosts = 0;
let mixedPosts = 0;
let remixPosts = 0;
let restarted = false;
const videoRequest = async (port, id = '', name = 'video', idem = 'video-fixture', expected = 200, duration = 15) => {
  const response = await fetch(`http://127.0.0.1:${port}/v1/videos${id ? '/' + id : ''}`, {
    method: id ? 'GET' : 'POST',
    headers: {
      'Content-Type': 'application/json',
      Authorization: 'Bearer sk-dwallet' + name,
      'Idempotency-Key': idem,
    },
    body: id ? undefined : JSON.stringify({ model: 'd-wallet-' + name, prompt: name, duration }),
    signal: AbortSignal.timeout(30000),
  });
  assert.equal(response.status, expected, 'video entry failed');
  if (expected !== 200) return;
  const receipt = await response.json();
  assert.equal(receipt.model, 'd-wallet-' + name);
  assert.equal(receipt.id, receipt.task_id);
  assert.match(receipt.id, /^task_/);
  assert.ok(!JSON.stringify(receipt).includes('fixture-provider-id'));
  assert.ok(!JSON.stringify(receipt).includes('crash-provider-id'));
  return receipt;
};
const gateway = http.createServer(async (req, res) => {
  try {
    assert.equal(req.headers.authorization, 'Bearer d-ci-gateway');
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    if (req.url === '/v1/videos/remote-child') {
      assert.equal(req.method, 'GET');
      res.end(JSON.stringify({ id: 'remote-child', status: 'cancelled', remixed_from_video_id: 'remote-parent' }));
      return;
    }
    if (req.url === '/v1/videos/crash-provider-id') {
      assert.equal(req.method, 'GET');
      assert.ok(restarted);
      res.end(JSON.stringify({ task_id: 'crash-provider-id', status: 'failed', data: { error: 'fixture' } }));
      return;
    }
    if (req.url === '/v1/videos/fixture-provider-id') {
      assert.equal(req.method, 'GET');
      res.setHeader('Content-Type', 'application/json');
      res.end(JSON.stringify({
        id: 'fixture-provider-id',
        status: restarted ? 'completed' : 'in_progress',
        video_url: 'https://cdn.example/result.mp4',
        usage: { total_tokens: 101 },
      }));
      return;
    }
    const body = JSON.parse(Buffer.concat(chunks).toString('utf8'));
    if (req.url === '/v1/videos/remote-parent/remix') {
      assert.equal(req.method, 'POST');
      assert.equal(body.model, 'd-wallet-remix');
      assert.equal(++remixPosts, 1);
      res.writeHead(202, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ task_id: 'remote-child', remixed_from_video_id: 'remote-parent' }));
      return;
    }
    if (req.url === '/v1/videos') {
      assert.equal(req.method, 'POST');
      if (body.prompt === 'mixed') {
        mixedPosts++;
        assert.equal(body.model, 'd-wallet-mixed');
        assert.equal(mixedPosts, 1);
        assert.equal(query("SELECT count(*) FROM task_submissions s JOIN media_dispatches d ON d.task_row_id=s.task_row_id WHERE s.model_name='d-wallet-mixed' AND s.state='active' AND s.reserved_quota=2000"), '1');
        pending.push(res);
        return;
      }
      assert.equal(body.model, 'dreamina-seedance-2.0-fast@ID70376');
      assert.equal(body.duration, 15);
      if (body.prompt === 'crash') {
        crashPosts++;
        if (crashPosts === 1) {
          // Accepted at the provider, but the process dies before any reply.
          pending.push(res);
          return;
        }
        assert.equal(crashPosts, 2);
        res.writeHead(429, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ error: { message: 'refused' } }));
        return;
      }
      videoPosts++;
      assert.equal(query('SELECT count(*) FROM media_dispatches'), '1');
      res.writeHead(504, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ task_id: 'fixture-provider-id', status: 504 }));
      return;
    }
    assert.equal(req.url, '/v1/chat/completions');
    const name = body.model.replace(/^d-wallet-/, '');
    assert.ok(['wallet', 'token', 'trust', 'stale', 'refund', 'restart'].includes(name));
    calls.set(name, (calls.get(name) ?? 0) + 1);
    if (name === 'restart') { pending.push(res); return; }
    res.setHeader('Content-Type', 'application/json');
    if (name === 'refund') {
      res.writeHead(400);
      res.end('{"error":{"message":"CI rejection","type":"invalid_request_error"}}');
      return;
    }
    res.end(JSON.stringify({ id: 'd-ci-response', object: 'chat.completion', model: body.model,
      choices: [{ index: 0, message: { role: 'assistant', content: 'ok' }, finish_reason: 'stop' }],
      usage: { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 } }));
  } catch (error) {
    failures.push(String(error)); res.writeHead(500); res.end('fixture failure');
  }
});
await new Promise((resolve, reject) => { gateway.once('error', reject); gateway.listen(38080, '127.0.0.2', resolve); });
const request = async (name, index, timeout = 30000) => {
  const response = await fetch(`http://127.0.0.1:${38001 + index % 2}/v1/chat/completions`, {
    method: 'POST', headers: { 'Content-Type': 'application/json', Authorization: `Bearer sk-dwallet${name}` },
    body: JSON.stringify({ model: `d-wallet-${name}`, messages: [{ role: 'user', content: 'fixture' }] }),
    signal: AbortSignal.timeout(timeout),
  });
  const body = await response.text();
  return { status: response.status, body };
};
const ready = async (port) => {
  try { return (await fetch(`http://127.0.0.1:${port}/api/status`, { signal: AbortSignal.timeout(2000) })).ok; }
  catch { return false; }
};
try {
  await waitFor(() => query("SELECT count(*) FROM balance_cache_repairs WHERE repaired_at=0") === '0', 'durable Redis repair in fresh candidate processes');
  assert.deepEqual(state('cache'), { wallet: 11000, remain: 11000, tokenUsed: 1000, used: 0, channelUsed: 0, requests: 0 });
  const cacheUserID = query("SELECT id FROM users WHERE username='d-wallet-cache'");
  const cacheTokenHash = createHmac('sha256', 'd-ci-crypto-only').update('dwalletcache').digest('hex');
  const cacheExists = execFileSync('docker', ['exec', process.env.TEST_REDIS_CONTAINER, 'redis-cli', '-n', '13', 'EXISTS', `user:${cacheUserID}`, `token:${cacheTokenHash}`], { encoding: 'utf8' }).trim();
  assert.equal(cacheExists, '0', 'fresh processes must invalidate both stale projections without replaying money');
  console.log('PostgreSQL and Redis outage/restart convergence passed with unchanged committed balances.');
  for (const [name, count, expected] of [['wallet', 16, 3], ['token', 16, 3], ['stale', 4, 0], ['trust', 8, 8], ['refund', 4, 0]]) {
    const results = await Promise.all(Array.from({ length: count }, (_, index) => request(name, index)));
    assert.equal(results.filter((r) => r.status === 200).length, expected, JSON.stringify({ name, results }));
    assert.ok(results.every((r) => r.status === 200 || r.status >= 400), name);
    assert.equal(calls.get(name) ?? 0, name === 'refund' ? count : expected, `upstream count for ${name}`);
    const expectedState = {
      wallet: { wallet: 0, remain: 54000, tokenUsed: 6000, used: 6000, channelUsed: 6000, requests: 3 },
      token: { wallet: 54000, remain: 0, tokenUsed: 6000, used: 6000, channelUsed: 6000, requests: 3 },
      stale: { wallet: 100, remain: 100, tokenUsed: 0, used: 0, channelUsed: 0, requests: 0 },
      trust: { wallet: 5984000, remain: 5984000, tokenUsed: 16000, used: 16000, channelUsed: 16000, requests: 8 },
      refund: { wallet: 12000, remain: 12000, tokenUsed: 0, used: 0, channelUsed: 0, requests: 0 },
    }[name];
    await waitFor(() => {
      const current = state(name);
      return Object.entries(expectedState).every(([key, value]) => current[key] === value);
    }, `financial state ${name}`, 30000);
    assert.deepEqual(state(name), expectedState);
    console.log(`Two-process ${name}: ${expected} successes, ${calls.get(name) ?? 0} upstream calls; balances verified.`);
  }
  const [video, duplicate] = await Promise.all([videoRequest(38001), videoRequest(38002)]);
  assert.equal(video.id, duplicate.id);
  assert.equal(videoPosts, 1);
  assert.equal(query("SELECT count(*) FROM media_dispatches WHERE provider_id='fixture-provider-id'"), '1');
  const interrupted = videoRequest(38001, '', 'crash').then(() => 'unexpected reply', () => 'interrupted');
  await waitFor(() => crashPosts === 1, 'provider accepted before receipt persistence', 15000);
  const unresolved = "FROM media_dispatches d JOIN tasks t ON t.id=d.task_row_id JOIN users u ON u.id=t.user_id WHERE u.username='d-wallet-crash' AND d.provider_id='' AND NOT d.rejected AND d.next_poll=0";
  const crashed = JSON.parse(query("SELECT json_build_object('id',t.task_id,'row',t.id) " + unresolved));
  assert.match(crashed.id, /^task_[A-Za-z0-9]+$/);
  assert.equal(state('crash').remain, 0);
  const mixed = [38001, 38002].map((port) => videoRequest(port, '', 'mixed').catch(() => null));
  await waitFor(() => mixedPosts === 1, 'ordinary primary accepted after unique reservation', 10000);
  const duplicateMixed = await Promise.race(mixed);
  assert.ok(duplicateMixed);
  assert.equal(duplicateMixed.status, 'queued');
  await videoRequest(38002, '', 'mixed', 'video-fixture', 409, 5);
  assert.equal(mixedPosts, 1);
  const abandoned = [request('restart', 0, 90000), request('restart', 1, 90000)].map((p) => p.catch(() => ({ status: 0 })));
  await waitFor(() => calls.get('restart') === 2, 'two reserved requests reached upstream', 30000);
  assert.equal(state('restart').wallet, 8000);
  assert.equal(state('restart').remain, 8000);
  assert.equal(pending.length, 4);
  assert.equal(pending[1].destroyed, false, 'mixed receipt must still be withheld');
  assert.equal(pending[0].destroyed, false, 'video response must still be withheld at process exit');
  execFileSync('docker', ['kill', 'newapi-batch-d-a', 'newapi-batch-d-b']);
  assert.equal(await interrupted, 'interrupted');
  assert.equal((await Promise.all(mixed)).filter(Boolean).length, 1);
  await Promise.all(abandoned);
  for (const response of pending) response.destroy();
  restarted = true;
  execFileSync('docker', ['start', 'newapi-batch-d-a']);
  await waitFor(() => ready(38001), 'candidate restart');
  await waitFor(() => state('restart').wallet === 12000 && state('restart').remain === 12000, 'expired ordinary reservation recovery');
  assert.deepEqual(state('restart'), { wallet: 12000, remain: 12000, tokenUsed: 0, used: 0, channelUsed: 0, requests: 0 });
  assert.equal(calls.get('restart'), 2, 'recovery must never contact upstream');
  assert.equal(query('SELECT count(*) ' + unresolved), '1');
  assert.equal((await videoRequest(38001, '', 'crash')).id, crashed.id);
  assert.equal((await videoRequest(38001, crashed.id, 'crash')).status, 'queued');
  await videoRequest(38001, '', 'crash', 'another', 401);
  await videoRequest(38001, crashed.id, 'video', 'ignored', 400);
  query("UPDATE tokens SET status=2 WHERE name='d-wallet-crash'");
  await videoRequest(38001, crashed.id, 'crash', 'ignored', 401);
  query("UPDATE tokens SET status=1, expired_time=1 WHERE name='d-wallet-crash'");
  await videoRequest(38001, '', 'crash', 'video-fixture', 401);
  query("UPDATE tokens SET expired_time=-1 WHERE name='d-wallet-crash'");
  assert.equal((await videoRequest(38001, crashed.id, 'crash')).status, 'queued');
  assert.equal(crashPosts, 1);
  // Advance only the synthetic dispatch age. The production delay is enforced.
  assert.ok(Number.isSafeInteger(crashed.row));
  query('UPDATE media_dispatches SET created_at=created_at-180 WHERE task_row_id=' + crashed.row);
  const operator = query("SELECT id,access_token FROM users WHERE username='d-video-operator'").split('|');
  await waitFor(() => query("SELECT count(*) FROM task_submissions WHERE model_name='d-wallet-mixed' AND state='transferred'") === '1', 'mixed delivery retained on lease expiry');
  assert.equal((await videoRequest(38001, '', 'mixed')).id, duplicateMixed.id);
  assert.equal(mixedPosts, 1);
  assert.deepEqual(state('mixed'), { wallet: 10000, remain: 10000, tokenUsed: 2000, used: 2000, channelUsed: 2000, requests: 1 });
  const mixedRow = Number(query("SELECT task_row_id FROM task_submissions WHERE model_name='d-wallet-mixed' AND state='transferred'"));
  assert.ok(Number.isSafeInteger(mixedRow) && mixedRow > 0);
  query('UPDATE media_dispatches SET created_at=created_at-180 WHERE task_row_id=' + mixedRow);
  const refused = await fetch('http://127.0.0.1:38001/api/task/cangyuan/reconcile', {
    method: 'POST', signal: AbortSignal.timeout(10000),
    headers: { Authorization: 'Bearer ' + operator[1], 'New-Api-User': operator[0], 'Content-Type': 'application/json' },
    body: JSON.stringify({ task_row_id: mixedRow, task_id: duplicateMixed.id, confirmed_rejected: true }),
  });
  assert.equal(refused.status, 200);
  assert.equal((await refused.json()).success, true);
  await waitFor(() => state('mixed').remain === 12000, 'confirmed uncharged ordinary order refund');
  assert.equal(mixedPosts, 1);
  assert.deepEqual(state('mixed'), { wallet: 12000, remain: 12000, tokenUsed: 0, used: 0, channelUsed: 0, requests: 1 });
  console.log('Mixed ordinary/dedicated routes: concurrent same-key winner, conflict, crash before reply, held charge and single reconciliation verified.');
  const bind = await fetch('http://127.0.0.1:38001/api/task/cangyuan/reconcile', {
    method: 'POST', signal: AbortSignal.timeout(10000),
    headers: { Authorization: 'Bearer ' + operator[1], 'New-Api-User': operator[0], 'Content-Type': 'application/json' },
    body: JSON.stringify({ task_row_id: crashed.row, task_id: crashed.id, provider_id: 'crash-provider-id' }),
  });
  assert.equal(bind.status, 200);
  assert.equal((await bind.json()).success, true);
  await waitFor(() => state('crash').remain === 2000, 'reconciled video refund');
  assert.equal((await videoRequest(38001, crashed.id, 'crash')).status, 'failed');
  assert.equal(crashPosts, 1, 'recovery must not resubmit a lost receipt');
  assert.equal((await videoRequest(38001, '', 'crash', 'another')).status, 'failed');
  assert.equal(crashPosts, 2);
  assert.deepEqual(state('crash'), { wallet: 12000, remain: 2000, tokenUsed: 0, used: 0, channelUsed: 0, requests: 2 });
  console.log('Lost receipt recovered by root reconciliation without replay. Exhausted token reads and refund verified.');
  await waitFor(async () => (await videoRequest(38001, video.id)).status === 'completed', 'video recovery');
  const replay = await videoRequest(38001);
  assert.equal(replay.id, video.id);
  assert.equal(replay.status, 'completed');
  assert.equal(replay.video_url, 'https://cdn.example/result.mp4');
  assert.equal(replay.usage.total_tokens, 101);
  assert.equal(videoPosts, 1);
  assert.deepEqual(state('video'), { wallet: 10000, remain: 10000, tokenUsed: 2000, used: 2000, channelUsed: 2000, requests: 1 });
  console.log('One video POST across two replicas and restart, with one settled charge.');
  const remix = async (parent = 'task_remix_parent') => {
    const response = await fetch(`http://127.0.0.1:38001/v1/videos/${parent}/remix`, {
      method: 'POST', signal: AbortSignal.timeout(15000),
      headers: { Authorization: 'Bearer sk-dwalletremix', 'Idempotency-Key': 'remix', 'Content-Type': 'application/json' },
      body: JSON.stringify({ prompt: 'fixture' }),
    });
    if (parent === 'task_remix_image') {
      assert.equal(response.status, 403);
      assert.equal((await response.json()).code, 'video_origin_unavailable');
      return;
    }
    assert.equal(response.status, 200);
    const receipt = await response.json();
    assert.match(receipt.id, /^task_/);
    assert.equal(receipt.id, receipt.task_id);
    assert.equal(receipt.remixed_from_video_id, parent);
    assert.ok(!JSON.stringify(receipt).includes('remote-'));
    return receipt;
  };
  const beforeRemix = state('remix');
  await remix('task_remix_image');
  assert.deepEqual(state('remix'), beforeRemix);
  assert.equal(query("SELECT count(*) FROM task_submissions WHERE model_name='d-wallet-remix'"), '0');
  const child = await remix();
  const parent = await videoRequest(38001, child.remixed_from_video_id, 'remix');
  assert.equal(parent.id, 'task_remix_parent');
  assert.ok(!JSON.stringify(parent).includes('remote-'));
  await waitFor(async () => (await videoRequest(38001, child.id, 'remix')).status === 'failed', 'native remix cancellation');
  assert.equal((await videoRequest(38001, child.id, 'remix')).remixed_from_video_id, parent.id);
  assert.equal((await remix()).id, child.id);
  assert.equal(remixPosts, 1);
  assert.deepEqual(state('remix'), { wallet: 12000, remain: 12000, tokenUsed: 0, used: 0, channelUsed: 0, requests: 1 });
  console.log('Registered remix route rejected image before reservation, returned public video parent, refunded one cancellation.');
  await waitFor(() => query("SELECT count(*) FROM task_submissions WHERE model_name LIKE 'd-wallet-%' AND (state IN ('active','settlement_pending') OR cache_pending)") === '0', 'D journals and cache markers drain');
  assert.deepEqual(failures, []);
  console.log('Ordinary reservations recovered after two process exits without duplicate refund or provider retry.');
} finally {
  for (const response of pending) response.destroy();
  await new Promise((resolve) => gateway.close(resolve));
}
