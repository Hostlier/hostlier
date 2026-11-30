import assert from 'node:assert/strict';
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import YAML from 'yaml';
import { createHostlierCloud } from '../index.js';

const digest = `ghcr.io/acme/demo@sha256:${'a'.repeat(64)}`;

function mockRunner({ domains = ['apps.example.com'] } = {}) {
  const specs = new Map();
  let domainCalls = 0;
  const run = async (args) => {
    const [command, target] = args;
    if (command === 'validate') return { stdout: '{"valid":true}', stderr: '' };
    if (command === 'domains') {
      domainCalls += 1;
      return { stdout: JSON.stringify({ domains }), stderr: '' };
    }
    if (command === 'deploy' || command === 'update') {
      const file = args[args.indexOf('--file') + 1];
      const spec = YAML.parse(await readFile(file, 'utf8'));
      const deployed = structuredClone(spec);
      deployed.image = deployed.source?.image ?? deployed.image;
      specs.set(deployed.name, deployed);
      return { stdout: JSON.stringify({ operationId: 'op-1' }), stderr: '' };
    }
    if (command === 'status') {
      const spec = specs.get(target);
      return {
        stdout: JSON.stringify({
          name: target,
          status: 'running',
          url: `https://${spec.route}`,
          spec,
          runtimeStatus: { running: true, readyReplicas: 1 },
        }),
        stderr: '',
      };
    }
    return { stdout: '{}', stderr: '' };
  };
  return { run, specs, getDomainCalls: () => domainCalls };
}

test('Node SDK sets deploy-time and magic variables across string and non-string fields', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'hostlier-sdk-vars-'));
  try {
    const bundlePath = join(dir, 'bundle.hostlier');
    const stateDirectory = join(dir, 'state');
    const bundle = [
      'version: 2',
      'name: ${{ var.APP }}',
      'replicas: ${{ var.REPLICAS }}',
      'swarm: ${{ hostlier.swarm }}',
      'vars:',
      '  APP: placeholder',
      '  TAG:',
      '    default: v1',
      '  PORT:',
      '    type: int',
      '    default: 8080',
      '  SECRET_REF:',
      '    secret: true',
      'source:',
      `  image: ${digest}`,
      'endpoint:',
      '  exposure: public',
      '  port: ${{ var.PORT }}',
      '  route: https://${{ var.SUBDOMAIN }}.${{ hostlier.domain }}/app',
      'proxy:',
      '  stripPrefix: ${{ var.STRIP }}',
      'command: ${{ var.CMD }}',
      'resources: ${{ var.RESOURCES }}',
      'configs:',
      '  app:',
      '    mount: /etc/app/config.txt',
      '    mode: ${{ var.MODE }}',
      '    content: "host=${{ hostlier.domain }} literal=$${{ var.RAW }} date=${{ time.date }}"',
      'env:',
      '  PIN: ${{ var.PIN }}',
      '  APP_PORT: ${{ var.PORT }}',
      '  TAG: ${{ var.TAG }}',
      '  SERVER: ${{ hostlier.server }}',
      '  HOST: ${{ hostlier.host }}',
      '  ARCH: ${{ hostlier.architecture }}',
      '  INJECTED: ${{ var.LITERAL_EXPR }}',
      'secrets:',
      '  API_KEY: secret://${{ var.SECRET_REF }}',
      '',
    ].join('\n');
    await writeFile(bundlePath, bundle, 'utf8');
    const runner = mockRunner({ domains: ['cloud.example.com'] });
    const cloud = await createHostlierCloud({
      bundlePath,
      stateDirectory,
      server: 'prod',
      swarm: 'core',
      architecture: 'arm64',
      vars: { TAG: 'v2-default', MODE: '0444' },
      run: runner.run,
    });

    await cloud.create({
      name: 'acme',
      vars: {
        SUBDOMAIN: 'acme',
        PORT: 9090,
        REPLICAS: 3,
        STRIP: true,
        CMD: ['/app/server', '--fast'],
        RESOURCES: { cpu: '0.5', memory: '256Mi' },
        PIN: '007',
        SECRET_REF: 'acme-api-key',
        LITERAL_EXPR: '${{ env.SHOULD_NOT_EXPAND }}',
      },
    });

    const deployed = runner.specs.get('acme');
    assert.equal(runner.getDomainCalls(), 1);
    assert.equal(deployed.name, 'acme');
    assert.equal(deployed.vars, undefined);
    assert.equal(deployed.replicas, 3);
    assert.equal(deployed.swarm, 'core');
    assert.equal(deployed.endpoint.port, 9090);
    assert.equal(deployed.endpoint.route, 'https://acme.cloud.example.com/app');
    assert.equal(deployed.route, 'https://acme.cloud.example.com/app');
    assert.equal(deployed.proxy.stripPrefix, true);
    assert.deepEqual(deployed.command, ['/app/server', '--fast']);
    assert.deepEqual(deployed.resources, { cpu: '0.5', memory: '256Mi' });
    assert.equal(deployed.configs.app.mode, 0o444);
    assert.match(deployed.configs.app.content, /host=cloud\.example\.com literal=\$\{\{ var\.RAW \}\} date=\d{4}-\d{2}-\d{2}/);
    assert.equal(deployed.env.PIN, '007');
    assert.equal(deployed.env.APP_PORT, '9090');
    assert.equal(deployed.env.TAG, 'v2-default');
    assert.equal(deployed.env.SERVER, 'prod');
    assert.equal(deployed.env.HOST, 'local');
    assert.equal(deployed.env.ARCH, 'arm64');
    assert.equal(deployed.env.INJECTED, '${{ env.SHOULD_NOT_EXPAND }}');
    assert.equal(deployed.secrets.API_KEY, 'secret://acme-api-key');

    // ensure() with matching vars succeeds idempotently; changed vars are rejected.
    const sameInput = {
      name: 'acme',
      vars: {
        SUBDOMAIN: 'acme',
        PORT: 9090,
        REPLICAS: 3,
        STRIP: true,
        CMD: ['/app/server', '--fast'],
        RESOURCES: { cpu: '0.5', memory: '256Mi' },
        PIN: '007',
        SECRET_REF: 'acme-api-key',
        LITERAL_EXPR: '${{ env.SHOULD_NOT_EXPAND }}',
      },
    };
    const ensured = await cloud.ensure(sameInput);
    assert.equal(ensured.ready, true);
    await assert.rejects(
      () => cloud.ensure({ ...sameInput, vars: { ...sameInput.vars, PORT: 9091 } }),
      /differs from the retained create intent/,
    );
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test('Node SDK enforces secret placement, missing vars, and rejects local sources from vars', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'hostlier-sdk-vars-err-'));
  try {
    const stateDirectory = join(dir, 'state');
    const runner = mockRunner();

    // Secret variable referenced in env must fail.
    const secretLeakBundle = join(dir, 'leak.hostlier');
    await writeFile(secretLeakBundle, [
      'version: 2',
      'name: demo',
      'vars:',
      '  TOKEN:',
      '    secret: true',
      'source:',
      `  image: ${digest}`,
      'endpoint:',
      '  exposure: public',
      '  port: 80',
      'env:',
      '  LEAK: ${{ var.TOKEN }}',
      '',
    ].join('\n'), 'utf8');
    const leakCloud = await createHostlierCloud({ bundlePath: secretLeakBundle, stateDirectory, run: runner.run });
    await assert.rejects(
      () => leakCloud.create({ name: 'demo', route: 'demo.example.com', vars: { TOKEN: 'secret://tok' } }),
      /can only be referenced in secrets/,
    );

    // Local build context injected through a variable must be rejected after expansion.
    const localSourceBundle = join(dir, 'local.hostlier');
    await writeFile(localSourceBundle, [
      'version: 2',
      'name: demo',
      'source: ${{ var.SRC }}',
      'endpoint:',
      '  exposure: public',
      '  port: 80',
      '',
    ].join('\n'), 'utf8');
    const localCloud = await createHostlierCloud({ bundlePath: localSourceBundle, stateDirectory, run: runner.run });
    await assert.rejects(
      () => localCloud.create({ name: 'demo2', route: 'demo2.example.com', vars: { SRC: { container: { context: '.' } } } }),
      /require a container image/,
    );
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});
