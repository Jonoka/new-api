import assert from 'node:assert/strict';
import http from 'node:http';

assert.equal(process.env.GITHUB_ACTIONS, 'true');
const mode = process.argv[2];
assert.ok(['count', 'generate'].includes(mode));
const calls = [];
const errors = [];
const upstream = http.createServer(async (req, res) => {
  calls.push(req.url);
  try {
    assert.equal(mode, 'generate', 'countTokens reached the upstream');
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const body = JSON.parse(Buffer.concat(chunks).toString());
    if (req.url === '/v1/chat/completions') {
      assert.equal(body.model, 'gpt-6.3-astra');
      assert.equal(body.reasoning_effort, 'high');
      assert.equal(body.messages[0].role, 'developer');
      assert.equal(body.max_completion_tokens, 64);
      for (const field of ['max_tokens', 'temperature', 'top_p', 'logprobs', 'top_logprobs']) {
        assert.equal(body[field], undefined, field);
      }
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({
        id: 'chatcmpl-ci', object: 'chat.completion', model: body.model,
        choices: [{ index: 0, message: { role: 'assistant', content: 'ok' }, finish_reason: 'stop' }],
        usage: { prompt_tokens: 3, completion_tokens: 1, total_tokens: 4 },
      }));
      return;
    }
    assert.match(req.url, /\/models\/gemini-fixture:(generateContent|streamGenerateContent\?alt=sse)$/);
    const stream = req.url.includes('streamGenerateContent');
    const output = JSON.stringify({
      candidates: [{ index: 0, content: { role: 'model', parts: [{ text: 'ok' }] }, finishReason: 'STOP' }],
      usageMetadata: { promptTokenCount: 3, candidatesTokenCount: 1, totalTokenCount: 4 },
    });
    res.writeHead(200, { 'Content-Type': stream ? 'text/event-stream' : 'application/json' });
    res.end(stream ? 'data: ' + output + '\n\n' : output);
  } catch (err) {
    errors.push(err.message);
    res.writeHead(400, { 'Content-Type': 'application/json' });
    res.end('{"error":{"message":"fixture mismatch"}}');
  }
});

async function request(path, body, authenticated = true) {
  const response = await fetch('http://127.0.0.1:3000' + path, {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      ...(authenticated ? { Authorization: 'Bearer sk-relaysynthetictoken' } : {}),
    },
    signal: AbortSignal.timeout(20000),
    body: JSON.stringify(body),
  });
  const text = await response.text();
  assert.deepEqual(errors, []);
  assert.equal(response.status, mode === 'count' ? 404 : 200, text);
  if (mode === 'count') {
    assert.equal(JSON.parse(text).error.type, 'invalid_request_error');
  } else {
    assert.match(text, /"ok"/);
  }
}

await new Promise((resolve, reject) => {
  upstream.once('error', reject);
  upstream.listen(38081, '127.0.0.2', resolve);
});
try {
  const contents = [{ role: 'user', parts: [{ text: 'hi' }] }];
  if (mode === 'count') {
    for (const version of ['v1beta', 'v1']) {
      const path = '/' + version + '/models/gemini-fixture:countTokens?alt=sse';
      await request(path, { contents });
      await request(path, { contents }, false);
    }
    assert.equal(calls.length, 0);
    console.log('Gemini countTokens returned four 404s with zero upstream requests.');
  } else {
    await request('/v1beta/models/gemini-fixture:generateContent', { contents });
    await request('/v1beta/models/gemini-fixture:streamGenerateContent?alt=sse', { contents });
    await request('/v1/chat/completions', {
      model: 'chat-fixture', max_tokens: 64, temperature: 0, top_p: 0, logprobs: false, top_logprobs: 0,
      messages: [{ role: 'system', content: 'context' }, { role: 'user', content: 'hi' }],
    });
    assert.equal(calls.length, 3);
    assert.match(calls[0], /:generateContent$/);
    assert.match(calls[1], /:streamGenerateContent\?alt=sse$/);
    assert.equal(calls[2], '/v1/chat/completions');
    console.log('Gemini generation, SSE generation and mapped GPT-6 Chat passed.');
  }
} finally {
  await new Promise((resolve) => upstream.close(resolve));
}
