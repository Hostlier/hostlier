import { spawn } from 'node:child_process';
import { createHash, randomBytes } from 'node:crypto';
import { link, lstat, mkdir, open, readFile, readdir, rm } from 'node:fs/promises';
import { dirname, isAbsolute, join, posix, resolve } from 'node:path';
import { createInterface } from 'node:readline';
import YAML from 'yaml';
import { controllerConnection, controllerOrigin } from './controller.js';

const memoryName = /^[a-z][a-z0-9-]{0,62}$/;
const receiptId = /^[a-zA-Z0-9_-]{1,128}$/;
const plain = value => value !== null && typeof value === 'object' && [Object.prototype, null].includes(Object.getPrototypeOf(value));
const only = (value, keys) => plain(value) && Object.keys(value).every(key => keys.includes(key));
const named = value => typeof value === 'string' && memoryName.test(value);

export function validateMemoryProject(project) {
  if (!only(project, ['version', 'kind', 'name', 'exports']) || project.version !== 3 || project.kind !== 'memory' || !named(project.name) || !plain(project.exports)) throw new Error('Memory projects require version 3, kind memory, a name and exports');
  const exports = Object.entries(project.exports);
  if (!exports.length || exports.length > 32) throw new Error('Memory projects require 1 to 32 exports');
  for (const [name, spec] of exports) {
    if (!named(name) || !only(spec, ['path', 'protocols', 'readOnly']) || typeof spec.path !== 'string' || Buffer.byteLength(spec.path) > 4096 || !spec.path.startsWith('/') || spec.path === '/' || spec.path.endsWith('/') || posix.normalize(spec.path) !== spec.path || /[\\\0\r\n]/.test(spec.path)) throw new Error('Memory exports require a name and a canonical absolute host path other than /');
    if (!Array.isArray(spec.protocols) || !spec.protocols.length || new Set(spec.protocols).size !== spec.protocols.length || spec.protocols.some(protocol => protocol !== 'webdav' && protocol !== 's3')) throw new Error('Memory export protocols must be unique: webdav and/or s3');
    if (spec.readOnly !== undefined && typeof spec.readOnly !== 'boolean') throw new Error('Memory export readOnly must be a boolean');
  }
  return project;
}

export async function readMemoryProject(file) {
  const raw = await readFile(file);
  if (raw.length > 1024 * 1024) throw new Error('Memory project exceeds 1 MiB');
  const document = YAML.parseDocument(raw.toString('utf8'), { uniqueKeys: true, strict: true });
  if (document.errors.length || document.warnings.length) throw new Error('Invalid memory project YAML');
  return validateMemoryProject(document.toJS({ maxAliasCount: 0 }));
}

function memoryAppPath(name) {
  if (!named(name)) throw new Error('Invalid Hostlier memory deployment name');
  return '/v1/apps/' + name;
}

function grantPath(name) {
  memoryAppPath(name);
  return '/v1/memory/' + name + '/grants';
}

export async function openHostlierMemoryController(options = {}) {
  const api = await controllerConnection(options);
  let origin = api.origin;
  try {
    if (options.controllerUrl) {
      const explicit = controllerOrigin(options.controllerUrl, options.allowInsecureLocalhost);
      if (origin && origin !== explicit) throw new Error('Memory credential belongs to another controller');
      origin = explicit;
    }
    if ((await api.commandJSON('GET', '/v1/memory', undefined, options.signal)).mode !== 'memory') throw new Error('This SDK client requires a memory controller');
  } catch (error) {
    api.close();
    throw error;
  }

  async function apply(plan, { signal } = {}) {
    if (typeof plan?.id !== 'string' || !receiptId.test(plan.id) || typeof plan.fingerprint !== 'string' || !plan.fingerprint || plan.spec?.kind !== 'memory') throw new Error('Expected a reviewed memory plan');
    const requestId = createHash('sha256').update('memory-apply:' + plan.id).digest('hex').slice(0, 32);
    return change('/v1/plans/' + plan.id + '/apply', { approved: true, fingerprint: plan.fingerprint, requestId }, signal);
  }
  async function change(path, body, signal) {
    const receipt = await api.approved('POST', path, body, signal);
    try { return await api.waitOperation(receipt.operationId, signal); }
    catch (cause) {
      if (!receipt.operationId || cause?.operationId) throw cause;
      throw Object.assign(new Error('Could not observe the accepted memory operation', { cause }), { operationId: receipt.operationId });
    }
  }
  async function plan(project, { signal } = {}) {
    const spec = typeof project === 'string' ? await readMemoryProject(project) : validateMemoryProject(project);
    return api.commandJSON('POST', '/v1/plans', { spec }, signal);
  }
  async function status(name, { signal } = {}) {
    const app = await api.commandJSON('GET', memoryAppPath(name), undefined, signal);
    if (app?.spec?.kind !== 'memory' || app.name !== name) throw new Error('Hostlier returned an invalid memory deployment');
    return app;
  }
  async function lifecycle(action, name, { signal } = {}) {
    await status(name, { signal });
    return change(memoryAppPath(name) + '/action', { action }, signal);
  }
  return {
    close: api.close,
    plan,
    apply,
    async deploy(project, options) { return apply(await plan(project, options), options); },
    async list({ signal } = {}) {
      const { applications } = await api.commandJSON('GET', '/v1/apps', undefined, signal);
      if (!Array.isArray(applications) || applications.some(app => app.spec?.kind !== 'memory')) throw new Error('Hostlier returned an invalid memory inventory');
      return applications;
    },
    status,
    async operation(id, { signal } = {}) {
      if (typeof id !== 'string' || !receiptId.test(id)) throw new Error('Invalid Hostlier operation ID');
      return api.commandJSON('GET', '/v1/operations/' + id, undefined, signal);
    },
    stop(name, options) { return lifecycle('stop', name, options); },
    start(name, options) { return lifecycle('start', name, options); },
    restart(name, options) { return lifecycle('restart', name, options); },
    delete(name, options) { return lifecycle('delete', name, options); },
    async grants(name, { signal } = {}) { return (await api.commandJSON('GET', grantPath(name), undefined, signal)).grants; },
    async grant(name, exportName, { output, readOnly = true, durationSeconds = 86400, signal } = {}) {
      const path = grantPath(name);
      if (!named(exportName) || typeof output !== 'string' || !output || typeof readOnly !== 'boolean' || !Number.isInteger(durationSeconds) || durationSeconds < 60 || durationSeconds > 2592000) throw new Error('Grant requires an export, an output file, and durationSeconds from 60 to 2592000');
      const credentialsFile = resolve(output);
      const file = await open(credentialsFile, 'wx', 0o600);
      let grant, saved = false;
      try {
        grant = await api.approved('POST', path, { export: exportName, readOnly, durationSeconds }, signal);
        if (typeof grant?.accessKeyId !== 'string' || !receiptId.test(grant.accessKeyId) || !grant.password || !grant.secretAccessKey) throw new Error('Hostlier returned an incomplete memory grant');
        await file.writeFile(JSON.stringify({ ...grant, ...(origin && { controller: origin }) }) + '\n');
        await file.sync();
        saved = true;
        return { id: grant.accessKeyId, credentialsFile, readOnly: grant.readOnly, expiresAt: grant.expiresAt };
      } catch (cause) {
        if (!grant?.accessKeyId) throw cause;
        throw Object.assign(new Error('Could not save the issued memory grant', { cause }), { grantId: grant.accessKeyId });
      } finally {
        try { await file.close(); }
        finally { if (!saved) await rm(credentialsFile, { force: true }); }
      }
    },
    async revoke(name, id, { signal } = {}) {
      if (typeof id !== 'string' || !receiptId.test(id)) throw new Error('Invalid Hostlier grant ID');
      await api.approved('DELETE', grantPath(name) + '/' + id, {}, signal);
    },
    async mount(name, exportName, directory, { signal } = {}) {
      if (!origin || !origin.startsWith('https://')) throw new Error('Native memory mounting requires the controller HTTPS origin');
      if (!named(exportName) || typeof directory !== 'string' || !directory) throw new Error('Mount requires an export and a mountpoint');
      const app = await status(name, { signal });
      if (!app.spec.exports[exportName]?.protocols?.includes('webdav')) throw new Error('This memory export does not enable WebDAV');
      const mountpoint = resolve(directory);
      if (!(await lstat(mountpoint)).isDirectory() || (await readdir(mountpoint)).length) throw new Error('Mountpoint must be an existing empty directory');
      const url = `${origin}/memory/webdav/${name}/${exportName}/`;
      const binary = process.platform === 'darwin' ? '/sbin/mount_webdav' : 'mount';
      if (!['darwin', 'linux'].includes(process.platform)) throw new Error('Native mounting requires macOS or Linux');
      const args = process.platform === 'darwin' ? ['-i', '-s', url, mountpoint] : ['-t', 'davfs', url, mountpoint];
      const result = await childResult(spawn(binary, args, { stdio: 'inherit', signal }));
      if (result.error || result.code !== 0) throw new Error('Native WebDAV mount failed', { cause: result.error });
      return { mountpoint, url };
    },
  };
}

function childResult(child) {
  return new Promise(resolve => {
    child.once('error', error => resolve({ error }));
    child.once('close', (code, signal) => resolve({ code, signal }));
  });
}

// Start the same native memory daemon used by the CLI, under the caller's account.
export async function startHostlierMemory(options = {}) {
  const { memoryRoot, stateDirectory, hostname, port = 7465, controllerBinary = 'hostlier-controller', startupTimeoutMs = 30000, signal } = options;
  signal?.throwIfAborted();
  if (!['darwin', 'linux'].includes(process.platform)) throw new Error('Memory controllers require macOS or Linux');
  if (typeof memoryRoot !== 'string' || !isAbsolute(memoryRoot) || typeof stateDirectory !== 'string' || !isAbsolute(stateDirectory) || typeof hostname !== 'string' || !hostname || !Number.isInteger(port) || port < 1 || port > 65535 || !Number.isSafeInteger(startupTimeoutMs) || startupTimeoutMs < 1) throw new Error('Supply absolute memoryRoot and stateDirectory paths, a hostname, and a valid port and startup timeout');
  const socketPath = options.socketPath ?? join(stateDirectory, 'controller.sock');
  const configPath = options.configPath ?? join(stateDirectory, 'config.yaml');
  if (!isAbsolute(socketPath) || !isAbsolute(configPath)) throw new Error('Memory config and socket paths must be absolute');
  if (resolve(stateDirectory) !== stateDirectory || !(await lstat(memoryRoot)).isDirectory()) throw new Error('Use a canonical state path and an existing memory root directory');
  for (let directory = stateDirectory; dirname(directory) !== directory; directory = dirname(directory)) {
    const info = await lstat(directory).catch(error => {
      if (error.code !== 'ENOENT') throw error;
    });
    if (info && !info.isDirectory()) throw new Error('Memory controller state must use directories without symlinks');
  }
  await mkdir(stateDirectory, { recursive: true, mode: 0o700 });
  if (!options.configPath) {
    const candidate = join(dirname(configPath), '.memory-config-' + randomBytes(12).toString('hex'));
    const file = await open(candidate, 'wx', 0o600);
    try {
      try { await file.writeFile(JSON.stringify({ version: 1, domains: [hostname] }) + '\n'); }
      finally { await file.close(); }
      try { await link(candidate, configPath); }
      catch (error) {
        if (error.code !== 'EEXIST') throw error;
        if (!(await lstat(configPath)).isFile()) throw new Error('Memory controller config must be a regular file');
      }
    } finally { await rm(candidate, { force: true }); }
  }
  const args = ['run', '--mode', 'memory', '--memory-root', memoryRoot, '--state-dir', stateDirectory, '--config', configPath, '--hostname', hostname, '--host', '127.0.0.1', '--port', String(port), '--socket', socketPath];
  const child = spawn(controllerBinary, args, { stdio: ['ignore', 'pipe', 'inherit'] });
  const done = childResult(child);
  const stop = async () => {
    child.kill('SIGTERM');
    const escalation = setTimeout(() => child.kill('SIGKILL'), 25000);
    try { await done; } finally { clearTimeout(escalation); }
  };
  const abort = () => { void stop(); };
  signal?.addEventListener('abort', abort, { once: true });
  if (signal?.aborted) abort();
  void done.then(() => signal?.removeEventListener('abort', abort));
  const lines = createInterface({ input: child.stdout });
  let timer;
  try {
    await Promise.race([
      new Promise((resolve, reject) => lines.once('line', line => {
        try {
          if (JSON.parse(line).running !== true) throw new Error('Memory controller did not report readiness');
          resolve();
        } catch (error) { reject(error); }
      })),
      done.then(result => { throw new Error('Memory controller exited before readiness', { cause: result.error }); }),
      new Promise((_, reject) => { timer = setTimeout(() => reject(new Error('Memory controller startup timed out')), startupTimeoutMs); }),
    ]);
    signal?.throwIfAborted();
  } catch (error) {
    await stop();
    throw error;
  } finally {
    clearTimeout(timer);
    lines.close();
    child.stdout.resume();
  }
  return {
    socketPath, port, stop,
    async wait() {
      const result = await done;
      if (result.error || result.code !== 0) throw new Error('Memory controller exited unsuccessfully', { cause: result.error });
    },
  };
}
