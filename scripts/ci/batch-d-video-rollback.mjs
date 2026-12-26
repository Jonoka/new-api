import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import http from 'node:http';

assert.equal(process.env.GITHUB_ACTIONS, 'true');
const postgres = process.env.TEST_POSTGRES_CONTAINER;
assert.ok(postgres);
const query = (sql) => execFileSync('docker', [
  'exec', postgres, 'psql', '-XAt', '-v', 'ON_ERROR_STOP=1', '-U', 'postgres', '-d', 'newapi_video_rollback', '-c', sql,
], { encoding: 'utf8' }).trim();
const request = async (path, headers, payload) => {
  const response = await fetch('http://127.0.0.1:38001' + path, {
    headers, method: payload ? 'POST' : 'GET', body: JSON.stringify(payload), signal: AbortSignal.timeout(10000),
  });
  return { status: response.status, body: await response.json() };
};
const sora = { Authorization: 'Bearer sk-dwalletsora', 'Content-Type': 'application/json' };
const legacy = await request('/v1/video/generations/task_legacy_video', sora);
assert.equal(legacy.status, 200);
assert.equal(legacy.body.id, 'task_legacy_video');
assert.equal(legacy.body.video_url, 'https://cdn.example/legacy.mp4');

// The pinned old reader has no converter for the new platform. Its supported
// status route must fail closed, while the authenticated owner's history works.
const taskID = query("SELECT task_id FROM tasks t JOIN users u ON t.user_id=u.id WHERE u.username='d-wallet-video' AND t.status='SUCCESS'");
assert.match(taskID, /^task_[A-Za-z0-9]+$/);
const unsupported = await request('/v1/video/generations/' + taskID, { Authorization: 'Bearer sk-dwalletvideo' });
assert.equal(unsupported.status, 400);
assert.equal(unsupported.body.code, 'invalid_channel_id');
const [owner, access] = query("SELECT id,access_token FROM users WHERE username='d-wallet-video'").split('|');
const history = await request('/api/task/self?task_id=' + taskID, { Authorization: 'Bearer ' + access, 'New-Api-User': owner });
assert.equal(history.status, 200);
assert.equal(history.body.success, true);
assert.equal(history.body.data.items.length, 1);
const [entry] = history.body.data.items;
assert.equal(entry.task_id, taskID);
assert.equal(entry.status, 'SUCCESS');
assert.equal(entry.result_url, 'https://cdn.example/result.mp4');
assert.equal(entry.data.usage.total_tokens, 101);
assert.ok(!JSON.stringify(entry).includes('fixture-provider-id'));
console.log('Production image read the old video. New platform unsupported by video converter, result URL and usage delivered through owner history.');

let writes = 0;
const upstream = http.createServer(async (req, res) => {
  const chunks = [];
  for await (const chunk of req) chunks.push(chunk);
  assert.equal(req.method, 'POST');
  assert.equal(req.url, '/v1/videos');
  assert.equal(JSON.parse(Buffer.concat(chunks)).model, 'd-wallet-sora');
  writes++;
  res.setHeader('Content-Type', 'application/json');
  res.end(JSON.stringify({ id: 'rollback-provider', status: 'queued' }));
});
await new Promise((resolve, reject) => { upstream.once('error', reject); upstream.listen(38080, '127.0.0.2', resolve); });
try {
  const submitted = await request('/v1/videos', sora, { model: 'd-wallet-sora', prompt: 'mock', duration: 4 });
  assert.equal(submitted.status, 200);
  assert.match(submitted.body.id, /^task_[A-Za-z0-9]+$/);
  const readback = await request('/v1/video/generations/' + submitted.body.id, sora);
  assert.equal(readback.status, 200);
  assert.equal(readback.body.id, submitted.body.id);
  assert.equal(readback.body.status, 'queued');
  assert.equal(writes, 1);
  assert.equal(query("SELECT count(*) FROM task_accountings a JOIN tasks t ON a.task_row_id=t.id JOIN users u ON u.id=t.user_id WHERE u.username='d-wallet-sora' AND a.charged_quota>0"), '1');
  assert.equal(query("SELECT count(*) FROM media_dispatches WHERE next_poll<>0"), '0');
  console.log('Production image accepted, charged and read back one new ordinary Sora job in the isolated clone.');
} finally {
  await new Promise((resolve) => upstream.close(resolve));
}
