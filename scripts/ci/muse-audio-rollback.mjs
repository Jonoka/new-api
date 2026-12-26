import assert from 'node:assert/strict';
import { ordinarySpeech, query } from './muse-audio-fixture.mjs';

const sql = (statement) => query(statement, 'newapi_video_rollback');
const task = sql(
  "SELECT t.task_id FROM tasks t JOIN users u ON u.id=t.user_id WHERE u.username='d-wallet-muse' AND t.status='SUCCESS'",
);
assert.match(task, /^task_[A-Za-z0-9]+$/);
const digest = () =>
  sql(
    "SELECT string_agg(md5(body),',' ORDER BY task_row_id) FROM audio_task_results",
  );
const before = digest();
assert.equal(before.split(',').length, 4);
const response = await fetch('http://127.0.0.1:38001/v1/audio/tasks/' + task, {
  headers: { Authorization: 'Bearer sk-dwalletmuse' },
  signal: AbortSignal.timeout(10000),
});
assert.ok(response.status >= 400);
assert.doesNotMatch(await response.text(), /secret-result|remote-muse/);
const [owner, access] = sql(
  "SELECT id,access_token FROM users WHERE username='d-wallet-muse'",
).split('|');
const history = await fetch(
  'http://127.0.0.1:38001/api/task/self?task_id=' + task,
  {
    headers: { Authorization: 'Bearer ' + access, 'New-Api-User': owner },
    signal: AbortSignal.timeout(10000),
  },
);
assert.equal(history.status, 200);
const { data } = await history.json();
assert.equal(data.items.length, 1);
assert.equal(data.items[0].status, 'SUCCESS');
assert.doesNotMatch(
  JSON.stringify(data.items),
  /secret-result|remote-muse|private-name|audio\/wav;base64/,
);
await ordinarySpeech();
assert.equal(digest(), before);
console.log(
  'PASS MuseProductionDowngrade: old image cannot deliver new audio, private bytes retained, old speech still works.',
);
