import assert from 'node:assert/strict';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { createHostlierCloud } from '../index.js';

test('supports workflow-backed standalone and service cron bundles', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'hostlier-wf-cron-'));
  try {
    const bundlePath = join(dir, 'cron.hostlier');
    await writeFile(bundlePath, [
      'version: 2',
      'kind: cron',
      'name: sync',
      'schedule: "0 * * * *"',
      'source:',
      '  workflow:',
      '    package: default-sync',
    ].join('\n'));

    const digest = 'a'.repeat(64);
    let deployed = null;
    const cloud = await createHostlierCloud({
      bundlePath,
      stateDirectory: join(dir, 'state'),
      credentialFile: join(dir, 'unused.json'),
      run: async (args) => {
        if (args[0] === 'validate') {
          return { stdout: '{}', stderr: '' };
        }
        if (args[0] === 'deploy') {
          return { stdout: JSON.stringify({ status: 'succeeded' }), stderr: '' };
        }
        if (args[0] === 'status') {
          deployed = {
            version: 2,
            kind: 'cron',
            name: 'customer-sync',
            port: 0,
            schedule: '0 * * * *',
            timeZone: 'Etc/UTC',
            source: { workflow: { package: 'billing-sync', digest, input: { mode: 'incremental' }, timeoutSeconds: 600 } },
          };
          return {
            stdout: JSON.stringify({ name: 'customer-sync', status: 'scheduled', spec: deployed }),
            stderr: '',
          };
        }
        throw new Error(`unexpected args: ${args.join(' ')}`);
      },
    });

    const status = await cloud.ensure({
      name: 'customer-sync',
      cronWorkflow: { package: 'billing-sync', input: { mode: 'incremental' }, timeoutSeconds: 600 },
    });
    assert.equal(status.ready, true);
    assert.equal(status.spec.source.workflow.package, 'billing-sync');
    assert.equal(status.spec.source.workflow.digest, digest);

    // Direct HTTP cron via cronHttp override (no container image or Go workflow required).
    const httpCloud = await createHostlierCloud({
      bundlePath,
      stateDirectory: join(dir, 'http-state'),
      credentialFile: join(dir, 'unused.json'),
      run: async (args) => {
        if (args[0] === 'validate') return { stdout: '{}', stderr: '' };
        if (args[0] === 'deploy') return { stdout: JSON.stringify({ status: 'succeeded' }), stderr: '' };
        if (args[0] === 'status') {
          return {
            stdout: JSON.stringify({
              name: 'customer-ping',
              status: 'scheduled',
              spec: {
                version: 2,
                kind: 'cron',
                name: 'customer-ping',
                port: 0,
                schedule: '0 * * * *',
                timeZone: 'Etc/UTC',
                http: { method: 'POST', url: 'https://api.example.com/ping', body: '{"ok":true}', timeoutSeconds: 30 },
              },
            }),
            stderr: '',
          };
        }
        throw new Error(`unexpected args: ${args.join(' ')}`);
      },
    });
    const httpStatus = await httpCloud.ensure({
      name: 'customer-ping',
      cronHttp: { method: 'POST', url: 'https://api.example.com/ping', body: '{"ok":true}', timeoutSeconds: 30 },
    });
    assert.equal(httpStatus.ready, true);
    assert.equal(httpStatus.spec.http.url, 'https://api.example.com/ping');
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});
