import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import http from 'node:http';

assert.equal(process.env.GITHUB_ACTIONS, 'true');
export function query(sql, database = 'newapi_candidate_smoke') {
  return execFileSync(
    'docker',
    [
      'exec',
      process.env.TEST_POSTGRES_CONTAINER,
      'psql',
      '-XAt',
      '-v',
      'ON_ERROR_STOP=1',
      '-U',
      'postgres',
      '-d',
      database,
      '-c',
      sql,
    ],
    { encoding: 'utf8' },
  ).trim();
}

export function wav() {
  const data = Buffer.alloc(44 + 3200);
  data.write('RIFF');
  data.writeUInt32LE(data.length - 8, 4);
  data.write('WAVEfmt ', 8);
  data.writeUInt32LE(16, 16);
  data.writeUInt16LE(1, 20);
  data.writeUInt16LE(1, 22);
  data.writeUInt32LE(16000, 24);
  data.writeUInt32LE(32000, 28);
  data.writeUInt16LE(2, 32);
  data.writeUInt16LE(16, 34);
  data.write('data', 36);
  data.writeUInt32LE(data.length - 44, 40);
  return data;
}

export async function ordinarySpeech() {
  let calls = 0;
  const gateway = http.createServer(async (req, res) => {
    assert.equal(req.url, '/v1/audio/speech');
    assert.equal(req.method, 'POST');
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    assert.equal(
      JSON.parse(Buffer.concat(chunks).toString()).model,
      'd-wallet-ordinary',
    );
    calls++;
    res.writeHead(200, { 'Content-Type': 'audio/wav' });
    res.end(wav());
  });
  await new Promise((resolve, reject) => {
    gateway.once('error', reject);
    gateway.listen(38080, '127.0.0.2', resolve);
  });
  try {
    const r = await fetch('http://127.0.0.1:38001/v1/audio/speech', {
      method: 'POST',
      headers: {
        Authorization: 'Bearer sk-dwalletordinary',
        'Content-Type': 'application/json',
      },
      body: JSON.stringify({
        model: 'd-wallet-ordinary',
        input: 'fixture',
        voice: 'alloy',
        response_format: 'wav',
      }),
      signal: AbortSignal.timeout(10000),
    });
    assert.equal(r.status, 200);
    assert.ok(Buffer.from(await r.arrayBuffer()).equals(wav()));
    assert.equal(calls, 1);
  } finally {
    await new Promise((resolve) => gateway.close(resolve));
  }
}
