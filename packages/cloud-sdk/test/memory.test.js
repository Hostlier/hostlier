import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { mkdtemp, writeFile, chmod, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { openHostlierMemory } from '../index.js';

test('memory SDK scopes reads to one export and never follows redirects', async t => {
  const requests = [];
  const fixture = Buffer.from([4, 0, 9, 255]);
  const server = createServer((req, res) => {
    requests.push({ url: req.url, method: req.method, auth: req.headers.authorization });
    if (req.url.endsWith('/redirect')) {
      res.writeHead(302, { location: '/outside' }).end();
    } else {
      res.end(fixture);
    }
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  t.after(() => server.close());
  const directory = await mkdtemp(join(tmpdir(), 'hostlier-memory-node-'));
  t.after(() => rm(directory, { recursive: true }));
  const grantFile = join(directory, 'grant.json');
  const controller = `http://127.0.0.1:${server.address().port}`;
  await writeFile(grantFile, JSON.stringify({ controller, username: 'test-key', password: 'test-secret', webdavPath: '/memory/webdav/library/files/', s3EndpointPath: '/memory/s3/library', bucket: 'files', region: 'us-east-1', accessKeyId: 'test-key', secretAccessKey: 'test-secret' }), { mode: 0o600 });
  const options = { grantFile, allowInsecureLocalhost: true };
  const memory = await openHostlierMemory(options);
  assert.deepEqual(await memory.readFile('folder/café #?.json'), fixture);
  await assert.rejects(memory.readFile('../outside'), /relative/);
  await assert.rejects(memory.readFile('redirect'), { status: 302 });
  const s3 = await openHostlierMemory({ ...options, protocol: 's3' });
  const stream = await s3.openFile('folder/café #?.json');
  assert.deepEqual(Buffer.from(await new Response(stream).arrayBuffer()), fixture);
  assert.deepEqual(requests.map(r => r.url), ['/memory/webdav/library/files/folder/caf%C3%A9%20%23%3F.json', '/memory/webdav/library/files/redirect', '/memory/s3/library/files/folder/caf%C3%A9%20%23%3F.json']);
  assert(requests.every(r => r.method === 'GET'));
  assert.equal(requests[0].auth, 'Basic ' + Buffer.from('test-key:test-secret').toString('base64'));
  assert.match(requests[2].auth, /^AWS4-HMAC-SHA256 Credential=test-key\/\d{8}\/us-east-1\/s3\/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=[a-f0-9]{64}$/);
  await assert.rejects(openHostlierMemory({ ...options, controllerUrl: 'https://example.test' }), /another controller/);
  await chmod(grantFile, 0o644);
  await assert.rejects(openHostlierMemory(options), /private regular file/);
});
