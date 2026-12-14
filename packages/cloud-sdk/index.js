import { createHash } from 'node:crypto';
import { mkdir, open, readFile, rename, rm, writeFile } from 'node:fs/promises';
import { dirname, join, resolve } from 'node:path';
import { isDeepStrictEqual } from 'node:util';
import YAML from 'yaml';
import { controllerRunner, cronLogPath, cronPath } from './controller.js';
import { expandProjectVars, validateVarMap } from './vars.js';
export { openHostlierMemory } from './memory.js';
export { openHostlierMemoryController, readMemoryProject, startHostlierMemory, validateMemoryProject } from './memory-control.js';

const namePattern = /^[a-z][a-z0-9-]{0,62}$/;
const postgresDatabasePattern = /^[a-z][a-z0-9_]{0,47}$/;
const variablePattern = /^[A-Za-z_][A-Za-z0-9_]*$/;
const sizeLimit = 1024 * 1024;

function identifier(value) {
  if (typeof value !== 'string' || !namePattern.test(value) || value.endsWith('-')) throw new Error('Invalid Hostlier application name');
  return value;
}

function parseProject(source, allowTemplates = false) {
  if (Buffer.byteLength(source) > sizeLimit) throw new Error('Bundle exceeds Hostlier’s 1 MiB configuration limit');
  const document = YAML.parseDocument(source, { uniqueKeys: true, strict: true });
  if (document.errors.length || document.warnings.length) throw new Error('Invalid bundled .hostlier YAML');
  const project = document.toJS({ maxAliasCount: 0 });
  if (!project || typeof project !== 'object' || Array.isArray(project)) throw new Error('Bundle must contain one project mapping');
  rejectLocalInputs(project, allowTemplates);
  return project;
}

function rejectLocalInputs(project, allowTemplates = false) {
  // A saved instance must not depend on mutable build files outside its pinned bundle.
  const templatedSource = allowTemplates && typeof project.source === 'string' && project.source.includes('${{');
  const validImageSource = project.source && typeof project.source === 'object' && project.source.image && Object.keys(project.source).every(key => key === 'image');
  const validWorkflowCronSource = project.kind === 'cron' && project.source && typeof project.source === 'object' && project.source.workflow && Object.keys(project.source).every(key => key === 'workflow');
  const validConfigs = !(typeof project.configs === 'object' && project.configs !== null && Object.values(project.configs).some(file => file && typeof file === 'object' && file.file));
  if (project.source && !templatedSource && !validImageSource && !validWorkflowCronSource || project.package || project.packages || !validConfigs) throw new Error('Cloud SDK bundles require a container image (or workflow source for kind: cron) and inline configuration; local source files and project package hooks are unsupported');
  if (project.sidecars && typeof project.sidecars === 'object' && !Array.isArray(project.sidecars)) {
    for (const member of Object.values(project.sidecars)) {
      if (member && typeof member === 'object' && !Array.isArray(member)) rejectLocalInputs(member, allowTemplates);
    }
  }
}

function environment(values) {
  if (!values || typeof values !== 'object' || Array.isArray(values)) throw new Error('Environment must be a string map');
  for (const [key, value] of Object.entries(values)) {
    if (!variablePattern.test(key) || typeof value !== 'string' || Buffer.byteLength(value) > 65536 || value.includes('\0')) throw new Error('Invalid environment entry');
  }
  return values;
}

function secretBindings(declared, values) {
  if (!values || typeof values !== 'object' || Array.isArray(values)) throw new Error('Secrets must be a stored secret reference map');
  for (const [key, value] of Object.entries(values)) {
    if (!variablePattern.test(key) || !Object.hasOwn(declared ?? {}, key)) throw new Error(`Bundle does not declare secret ${key}`);
    if (typeof value !== 'string' || !/^secret:\/\/[^\s]{1,247}$/.test(value)) throw new Error('Secrets must use stored secret:// references');
    declared[key] = value;
  }
}

function sidecarSecretBindings(project, values) {
  if (!values || typeof values !== 'object' || Array.isArray(values)) throw new Error('Sidecar secrets must map sidecar names to stored secret references');
  for (const [name, bindings] of Object.entries(values)) {
    if (!Object.hasOwn(project.sidecars ?? {}, name)) throw new Error(`Bundle does not declare sidecar ${name}`);
    secretBindings(project.sidecars[name].secrets, bindings);
  }
}

function postgresDatabase(project, databaseName) {
  if (databaseName === undefined) return;
  if (typeof databaseName !== 'string' || !postgresDatabasePattern.test(databaseName)) throw new Error('Invalid PostgreSQL database name');
  const steps = project.workflow?.steps;
  const matches = Array.isArray(steps) ? steps.filter(item => item?.id === 'database') : [];
  if (matches.length !== 1 || matches[0].package !== 'postgres' || matches[0].config?.mode !== 'new-database') throw new Error('Bundle does not declare a PostgreSQL new-database workflow step named database');
  matches[0].config.database = databaseName;
}

function resources(value) {
  if (!value || typeof value !== 'object' || Array.isArray(value) || typeof value.cpu !== 'string' || typeof value.memory !== 'string') throw new Error('CPU and memory must both be supplied as Hostlier quantities');
  return { cpu: value.cpu, memory: value.memory };
}

function volumeBytes(value) {
  const parts = /^([1-9][0-9]*)(Ki|Mi|Gi|Ti)$/.exec(value);
  if (!parts) return undefined;
  const shift = { Ki: 10n, Mi: 20n, Gi: 30n, Ti: 40n }[parts[2]];
  const bytes = BigInt(parts[1]) << shift;
  return bytes <= 9223372036854775807n ? bytes : undefined;
}

function render(project) {
  const source = YAML.stringify(project);
  if (Buffer.byteLength(source) > sizeLimit) throw new Error('Rendered project exceeds Hostlier’s configuration limit');
  return source;
}

const workflowDigestPattern = /^[a-f0-9]{64}$/;

function normalizeCronWorkflowValue(value) {
  if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error('Workflow cron target must be an object');
  const pkg = typeof value.package === 'string' ? value.package.trim() : '';
  identifier(pkg);
  const entry = { package: pkg };
  if (value.digest !== undefined && value.digest !== '') {
    if (typeof value.digest !== 'string' || !workflowDigestPattern.test(value.digest.trim())) throw new Error('Invalid Hostlier workflow digest');
    entry.digest = value.digest.trim();
  }
  if (value.timeoutSeconds !== undefined && value.timeoutSeconds !== 0) {
    if (!Number.isInteger(value.timeoutSeconds) || value.timeoutSeconds < 1 || value.timeoutSeconds > 86400) throw new Error('Workflow timeoutSeconds must be an integer between 1 and 86400');
    entry.timeoutSeconds = value.timeoutSeconds;
  }
  const input = value.input === undefined ? {} : value.input;
  const encoded = JSON.stringify(input);
  if (encoded === undefined || Buffer.byteLength(encoded) >= 64 * 1024) throw new Error('Workflow input must be JSON smaller than 64 KiB');
  entry.input = JSON.parse(encoded);
  return entry;
}

function normalizeCronHTTPValue(value) {
  if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error('HTTP cron target must be an object');
  const url = typeof value.url === 'string' ? value.url.trim() : '';
  if (!url || (!url.startsWith('https://') && !url.startsWith('http://'))) throw new Error('HTTP cron url must start with http:// or https://');
  const method = (typeof value.method === 'string' && value.method.trim() ? value.method.trim() : 'GET').toUpperCase();
  if (!['GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'HEAD'].includes(method)) throw new Error('Invalid HTTP cron method');
  const entry = { method, url };
  if (value.headers !== undefined) {
    if (!value.headers || typeof value.headers !== 'object' || Array.isArray(value.headers)) throw new Error('HTTP cron headers must be a string map');
    entry.headers = { ...value.headers };
  }
  if (value.body !== undefined && value.body !== '') entry.body = String(value.body);
  if (value.timeoutSeconds !== undefined && value.timeoutSeconds !== 0) {
    if (!Number.isInteger(value.timeoutSeconds) || value.timeoutSeconds < 1 || value.timeoutSeconds > 300) throw new Error('HTTP cron timeoutSeconds must be an integer between 1 and 300');
    entry.timeoutSeconds = value.timeoutSeconds;
  }
  return entry;
}

function applyCronHTTPs(project, cronHttp, cronHttps) {
  if (cronHttp !== undefined) {
    if (project.kind !== 'cron') throw new Error('cronHttp requires a kind: cron bundle');
    project.http = normalizeCronHTTPValue(cronHttp);
    delete project.source;
    delete project.image;
    delete project.command;
    delete project.args;
  }
  if (cronHttps !== undefined) {
    if (!cronHttps || typeof cronHttps !== 'object' || Array.isArray(cronHttps)) throw new Error('cronHttps must map cron job names to HTTP targets');
    if (project.kind === 'cron') throw new Error('cronHttps applies to service-attached cron jobs, not standalone crons');
    for (const [jobName, target] of Object.entries(cronHttps)) {
      if (!Object.hasOwn(project.cron ?? {}, jobName)) throw new Error(`Bundle does not declare cron job ${jobName}`);
      project.cron[jobName].http = normalizeCronHTTPValue(target);
      delete project.cron[jobName].workflow;
      delete project.cron[jobName].command;
      delete project.cron[jobName].args;
    }
  }
}

function applyCronWorkflows(project, cronWorkflow, cronWorkflows) {
  if (cronWorkflow !== undefined) {
    if (project.kind !== 'cron') throw new Error('cronWorkflow requires a kind: cron bundle');
    project.source = { workflow: normalizeCronWorkflowValue(cronWorkflow) };
    delete project.image;
    delete project.command;
    delete project.args;
  }
  if (cronWorkflows !== undefined) {
    if (!cronWorkflows || typeof cronWorkflows !== 'object' || Array.isArray(cronWorkflows)) throw new Error('cronWorkflows must map cron job names to workflow targets');
    if (project.kind === 'cron') throw new Error('cronWorkflows applies to service-attached cron jobs, not standalone crons');
    for (const [jobName, target] of Object.entries(cronWorkflows)) {
      if (!Object.hasOwn(project.cron ?? {}, jobName)) throw new Error(`Bundle does not declare cron job ${jobName}`);
      project.cron[jobName].workflow = normalizeCronWorkflowValue(target);
      delete project.cron[jobName].command;
      delete project.cron[jobName].args;
    }
  }
}

// Normalize only the cron defaults the controller adds to a reviewed project.
function normalizeCron(project) {
  const normalizeWorkflow = wf => {
    if (wf && typeof wf === 'object' && !Array.isArray(wf) && wf.input === undefined) wf.input = {};
  };
  const normalize = schedule => {
    if (typeof schedule?.schedule !== 'string') return;
    schedule.schedule = schedule.schedule.trim();
    if (!schedule.timeZone) schedule.timeZone = 'Etc/UTC';
    if (Array.isArray(schedule.args) && schedule.args.length === 0) delete schedule.args;
    normalizeWorkflow(schedule.workflow);
  };
  if (project.kind === 'cron') {
    normalize(project);
    if (project.port === undefined) project.port = 0;
    if (project.env && Object.keys(project.env).length === 0) delete project.env;
    normalizeWorkflow(project.source?.workflow);
  }
  for (const schedule of Object.values(project.cron ?? {})) normalize(schedule);
}

// Strip canonical secret:// prefixes the controller normalizes away during planning.
function normalizeSecretRefs(project) {
  if (!project || typeof project !== 'object') return;
  const strip = v => typeof v === 'string' && v.startsWith('secret://') ? v.slice('secret://'.length) : v;
  if (project.secrets && typeof project.secrets === 'object') {
    for (const [k, v] of Object.entries(project.secrets)) project.secrets[k] = strip(v);
  }
  if (project.configs && typeof project.configs === 'object') {
    for (const cfg of Object.values(project.configs)) {
      if (cfg && typeof cfg === 'object' && cfg.secret !== undefined) cfg.secret = strip(cfg.secret);
    }
  }
  if (project.auth?.secret !== undefined) project.auth.secret = strip(project.auth.secret);
  if (project.api?.auth?.secret !== undefined) project.api.auth.secret = strip(project.api.auth.secret);
  if (project.sidecars && typeof project.sidecars === 'object') {
    for (const member of Object.values(project.sidecars)) normalizeSecretRefs(member);
  }
}

async function atomicWrite(path, value) {
  const temporary = `${path}.${process.pid}.tmp`;
  try {
    await writeFile(temporary, value, { flag: 'wx', mode: 0o600 });
    await rename(temporary, path);
  } finally {
    await rm(temporary, { force: true });
  }
}

async function locked(directory, task) {
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const lockPath = join(directory, '.lock');
  const lock = await open(lockPath, 'wx', 0o600).catch(error => {
    if (error.code === 'EEXIST') throw new Error('This instance is already being changed; inspect its operation before retrying');
    throw error;
  });
  try { return await task(); } finally { await lock.close(); await rm(lockPath, { force: true }); }
}

/** Bind an immutable vendor template to a direct controller credential. */
export async function createHostlierCloud(options) {
  if (!options?.bundlePath || !options?.stateDirectory) throw new Error('bundlePath and stateDirectory are required');
  const resolvedBundlePath = resolve(options.bundlePath);
  const bundleDirectory = dirname(resolvedBundlePath);
  const source = await readFile(resolvedBundlePath, 'utf8');
  const template = parseProject(source, true);
  const defaultVars = validateVarMap(options.vars, 'vars');
  const digest = createHash('sha256').update(source).digest('hex');
  const root = resolve(options.stateDirectory);
  const execute = options.run ?? await controllerRunner({ credentialFile: options.credentialFile, allowInsecureLocalhost: options.allowInsecureLocalhost });
  const profile = options.server ? ['--server', options.server] : [];
  const invoke = (args, signal, cwd = root) => execute([...args, ...profile], { cwd, signal });
  const pathFor = id => join(root, identifier(id));

  async function load(id) {
    const directory = pathFor(id);
    const metadata = JSON.parse(await readFile(join(directory, 'instance.json'), 'utf8'));
    const project = parseProject(await readFile(join(directory, '.hostlier'), 'utf8'));
    if (metadata.name !== id || metadata.bundleDigest !== digest || project.name !== id) throw new Error('Instance bundle differs from this SDK release; use its pinned bundle or an explicit upgrade');
    return { directory, metadata, project };
  }

  async function save(directory, project, metadata) {
    await atomicWrite(join(directory, '.hostlier'), render(project));
    await atomicWrite(join(directory, 'instance.json'), JSON.stringify(metadata));
  }

  async function validate(directory, project, signal) {
    const candidate = join(directory, 'candidate.hostlier');
    await atomicWrite(candidate, render(project));
    try {
      await invoke(['validate', '--file', candidate], signal, directory);
      return candidate;
    } catch (error) { await rm(candidate, { force: true }); throw error; }
  }

  async function apply(directory, project, command, signal) {
    const candidate = await validate(directory, project, signal);
    try {
      await pending(directory, command, project);
      try { return await invoke([command, '--file', candidate], signal, directory); }
      catch (error) {
        if (error.beforeApply) await rm(join(directory, 'pending.json'), { force: true });
        throw error;
      }
    } finally { await rm(candidate, { force: true }); }
  }

  async function pending(directory, action, project) {
    await atomicWrite(join(directory, 'pending.json'), JSON.stringify({ action, project, bundleDigest: digest }));
  }

  async function finish(directory, project, metadata) {
    await save(directory, project, metadata);
    await rm(join(directory, 'pending.json'), { force: true });
  }

  async function markRetired(directory, name) {
    await atomicWrite(join(directory, 'retired.json'), JSON.stringify({ name, bundleDigest: digest, disposition: 'purged' }));
    for (const file of ['instance.json', '.hostlier', 'pending.json']) await rm(join(directory, file), { force: true });
  }

  async function readStatus(name, signal, directory) {
    const response = await invoke(['status', name, '--json'], signal, directory);
    let status;
    try { status = JSON.parse(response.stdout); } catch { throw new Error('Hostlier returned invalid application status after a change'); }
    if (status?.name !== name || status.spec?.name !== name) throw new Error('Hostlier returned invalid application status');
    return status;
  }

  async function readInventory(signal, directory) {
    const result = await invoke(['status', '--json'], signal, directory);
    let inventory;
    try { inventory = JSON.parse(result.stdout); } catch { throw new Error('Hostlier returned invalid controller operation inventory'); }
    if (!Array.isArray(inventory?.applications) || !Array.isArray(inventory?.operations)) throw new Error('Hostlier returned invalid controller operation inventory');
    return inventory;
  }

  function confirmedSpec(status, name) {
    if (status?.name !== name || status.spec?.name !== name) throw new Error('Hostlier did not confirm the pinned deployed image; inspect status before another change');
    if (status.spec.kind === 'cron' && status.spec.http) {
      if (typeof status.spec.http.url !== 'string' || !status.spec.http.url) {
        throw new Error('Hostlier did not confirm a deployed HTTP cron URL; inspect status before another change');
      }
      return parseProject(render(status.spec));
    }
    if (status.spec.kind === 'cron' && status.spec.source?.workflow) {
      if (typeof status.spec.source.workflow.digest !== 'string' || !workflowDigestPattern.test(status.spec.source.workflow.digest)) {
        throw new Error('Hostlier did not confirm the pinned deployed workflow digest; inspect status before another change');
      }
      return parseProject(render(status.spec));
    }
    if (typeof status.spec.image !== 'string' || !status.spec.image.includes('@sha256:') || status.spec.source && status.spec.source.image !== status.spec.image) throw new Error('Hostlier did not confirm the pinned deployed image; inspect status before another change');
    return parseProject(render(status.spec));
  }

  async function observed(name, signal, directory) {
    return confirmedSpec(await readStatus(name, signal, directory), name);
  }

  function ready(status) {
    if (status.cronReconcilePending) return false;
    if (status.spec.kind === 'cron') return ['scheduled', 'paused'].includes(status.status);
    return status.status === 'running' && typeof status.url === 'string' && !!status.url && status.runtimeStatus?.running !== false && (status.runtimeStatus?.readyReplicas === undefined || status.runtimeStatus.readyReplicas > 0);
  }

  async function assertNoPending(directory) {
    try { await readFile(join(directory, 'pending.json')); }
    catch (error) { if (error.code === 'ENOENT') return; throw error; }
    throw new Error('A previous change has an uncertain result; inspect Hostlier status and the saved pending.json before retrying');
  }

  async function assertCurrent(name, project, signal, directory) {
    if (!isDeepStrictEqual(await observed(name, signal, directory), project)) throw new Error('Hostlier desired configuration changed outside this SDK; inspect and reconcile it before another change');
  }

  async function resolveControllerDomain(signal) {
    const response = await invoke(['domains', 'list', '--json'], signal);
    let parsed;
    try { parsed = JSON.parse(response.stdout); } catch { throw new Error('Hostlier returned invalid controller domains'); }
    const domain = Array.isArray(parsed?.domains) ? parsed.domains[0] : undefined;
    if (typeof domain !== 'string' || !domain) throw new Error('Controller has no configured domains for hostlier.domain');
    return domain;
  }

  async function createProject({ name, route, routes = {}, env = {}, secrets = {}, sidecarSecrets = {}, vars, domain, swarm, architecture, databaseName, cronWorkflow, cronWorkflows, cronHttp, cronHttps, compute, replicas, signal }) {
    identifier(name);
    const cloned = structuredClone(template);
    cloned.name = name;
    const mergedVars = { ...defaultVars, ...validateVarMap(vars, 'vars') };
    const { project, expandedRoutes } = await expandProjectVars(cloned, {
      vars: mergedVars,
      domain: domain ?? options.domain,
      server: options.server,
      host: options.host,
      swarm: swarm ?? options.swarm,
      architecture: architecture ?? options.architecture,
      bundleDirectory,
      signal,
      resolveDomain: () => resolveControllerDomain(signal),
    });
    rejectLocalInputs(project, false);
    project.name = name;
    if (!routes || typeof routes !== 'object' || Array.isArray(routes)) throw new Error('routes must map endpoint names to customer addresses');
    if (project.kind === 'cron') {
      if (route !== undefined || Object.keys(routes).length || replicas !== undefined) throw new Error('Standalone cron jobs cannot receive routes or replica counts');
    } else if (project.endpoints && Object.keys(project.endpoints).length) {
      const names = Object.keys(project.endpoints).sort();
      const primary = project.primaryEndpoint || ['http', 'main', 'default'].find(name => name in project.endpoints) || names[0];
      for (const endpointName of Object.keys(routes)) if (!Object.hasOwn(project.endpoints, endpointName)) throw new Error('Route names an unknown endpoint');
      for (const [endpointName, endpoint] of Object.entries(project.endpoints)) {
        if (endpoint.exposure !== 'public' && endpoint.exposure !== 'internal') continue;
        let address = endpointName === primary ? route ?? routes[endpointName] : routes[endpointName];
        if (!address && (expandedRoutes.has(`endpoint:${endpointName}`) || (endpointName === primary && expandedRoutes.has('primary')))) {
          address = typeof endpoint.route === 'string' && endpoint.route ? endpoint.route : (endpointName === primary ? project.route : undefined);
        }
        if (typeof address !== 'string' || !address) throw new Error(`Customer route required for routed endpoint ${endpointName}`);
        endpoint.route = address;
        if (endpointName === primary) project.route = address;
      }
    } else if (project.version === 1 || project.endpoint?.exposure === 'public' || project.endpoint?.exposure === 'internal') {
      let resolvedRoute = route;
      if (!resolvedRoute && expandedRoutes.has('primary')) {
        resolvedRoute = project.endpoint?.route || project.route;
      }
      if (typeof resolvedRoute !== 'string' || !resolvedRoute) throw new Error('Customer route required for routed application');
      project.route = resolvedRoute;
      if (project.endpoint) project.endpoint.route = resolvedRoute;
    } else if (route !== undefined) {
      throw new Error('Private application cannot receive an edge route');
    }
    project.env = { ...project.env, ...environment(env) };
    secretBindings(project.secrets, secrets);
    sidecarSecretBindings(project, sidecarSecrets);
    postgresDatabase(project, databaseName);
    applyCronWorkflows(project, cronWorkflow, cronWorkflows);
    applyCronHTTPs(project, cronHttp, cronHttps);
    if (compute) project.resources = resources(compute);
    if (replicas !== undefined) project.replicas = replicas;
    normalizeCron(project);
    return project;
  }

  async function cron(command, name, signal, ...args) {
    cronPath(name);
    const reply = await invoke(['cron', command, name, ...args, '--json'], signal);
    return JSON.parse(reply.stdout);
  }

  function canonical(value) {
    if (Array.isArray(value)) return value.map(canonical);
    if (value && typeof value === 'object') return Object.fromEntries(Object.keys(value).sort().map(key => [key, canonical(value[key])]));
    return value;
  }

  function createDigest(project) { return createHash('sha256').update(JSON.stringify(canonical(project))).digest('hex'); }

  return {
    bundleDigest: digest,
    async cronStatus(name, { signal } = {}) { return cron('status', name, signal); },
    async cronHistory(name, { signal } = {}) { return (await cron('history', name, signal)).runs; },
    async cronLogs(name, runId, { tail, signal } = {}) {
      cronLogPath(cronPath(name), runId, tail);
      return (await cron('logs', name, signal, runId, ...(tail === undefined ? [] : ['--tail', String(tail)]))).text;
    },
    async pauseCron(name, { signal } = {}) { return cron('pause', name, signal); },
    async resumeCron(name, { signal } = {}) { return cron('resume', name, signal); },
    async runCronNow(name, { signal } = {}) { return cron('run-now', name, signal); },
    async deleteCron(name, { signal } = {}) { return cron('delete', name, signal); },
    async setSecret(name, value, { signal } = {}) {
      identifier(name);
      if (!(typeof value === 'string' || value instanceof Uint8Array) || Buffer.byteLength(value) < 1 || Buffer.byteLength(value) > 65536) throw new Error('Invalid stored secret value');
      await execute(['secret', 'set', name, '--stdin', ...profile], { cwd: root, signal, input: value });
    },
    async setInstanceSecret(app, name, value, { signal } = {}) {
      identifier(app); identifier(name);
      if (!(typeof value === 'string' || value instanceof Uint8Array) || Buffer.byteLength(value) < 1 || Buffer.byteLength(value) > 65536) throw new Error('Invalid stored secret value');
      await execute(['secret', 'set', name, '--stdin', '--app', app, ...profile], { cwd: root, signal, input: value });
    },
    async deleteSecret(name, { signal } = {}) {
      identifier(name);
      await invoke(['secret', 'delete', name], signal);
    },
    async statusSnapshot(name, { signal } = {}) {
      identifier(name);
      const status = await readStatus(name, signal, root);
      return { ...status, ready: ready(status) };
    },
    async recoverPending(name, expectedImageDigest, { signal } = {}) {
      const directory = pathFor(name);
      return locked(directory, async () => {
        const record = JSON.parse(await readFile(join(directory, 'pending.json'), 'utf8'));
        if (record.bundleDigest !== digest || record.project?.name !== name || !['deploy', 'update', 'compute'].includes(record.action)) throw new Error('Invalid or mismatched pending Hostlier operation');
        const status = await readStatus(name, signal, directory);
        const actual = confirmedSpec(status, name);
        const actualNormalized = structuredClone(actual);
        normalizeSecretRefs(actualNormalized);
        const wanted = parseProject(render(record.project));
        wanted.image = actual.image;
        if (wanted.source) wanted.source.image = actual.image;
        normalizeCron(wanted);
        normalizeSecretRefs(wanted);
        if (!ready(status) || actual.image !== expectedImageDigest || !isDeepStrictEqual(wanted, actualNormalized)) throw new Error('Pending operation is not confirmed ready with the exact desired project; reconcile manually');
        const metadata = { name, bundleDigest: digest };
        if (record.action === 'deploy') metadata.createDigest = createDigest(record.project);
        await finish(directory, actual, metadata);
        return { ...status, ready: true };
      });
    },
    async purge(name, { signal } = {}) {
      const directory = pathFor(name);
      return locked(directory, async () => {
        await assertNoPending(directory);
        const { project } = await load(name);
        await assertCurrent(name, project, signal, directory);
        const inventory = await readInventory(signal, directory);
        await atomicWrite(join(directory, 'pending.json'), JSON.stringify({ action: 'purge', project, bundleDigest: digest, knownOperations: inventory.operations.map(operation => operation.id) }));
        const result = await invoke(['delete', name, '--purge'], signal, directory);
        await markRetired(directory, name);
        return result;
      });
    },
    async recoverPendingPurge(name, { signal } = {}) {
      const directory = pathFor(name);
      return locked(directory, async () => {
        const record = JSON.parse(await readFile(join(directory, 'pending.json'), 'utf8'));
        if (record.action !== 'purge' || record.bundleDigest !== digest || record.project?.name !== name || !Array.isArray(record.knownOperations)) throw new Error('No recoverable pending purge');
        const inventory = await readInventory(signal, directory);
        const exists = inventory.applications.some(app => app.name === name);
        const known = new Set(record.knownOperations);
        const newActions = inventory.operations.filter(operation => !known.has(operation.id) && operation.kind === 'action' && operation.name === name);
        const successfulPurges = newActions.filter(operation => operation.action === 'delete' && operation.status === 'succeeded' && operation.purge === true);
        if (!exists && newActions.length === 1 && successfulPurges.length === 1) return markRetired(directory, name);
        if (exists && newActions.length === 0) {
          await assertCurrent(name, record.project, signal, directory);
          const result = await invoke(['delete', name, '--purge'], signal, directory);
          await markRetired(directory, name);
          return result;
        }
        throw new Error('Controller did not confirm a safe permanent deletion or retry');
      });
    },
    async confirmPurge(name, operationId, { signal } = {}) {
      if (typeof operationId !== 'string' || !/^[A-Za-z0-9_-]{1,128}$/.test(operationId)) throw new Error('Invalid Hostlier operation ID');
      const directory = pathFor(name);
      return locked(directory, async () => {
        const record = JSON.parse(await readFile(join(directory, 'pending.json'), 'utf8'));
        if (record.action !== 'purge' || record.bundleDigest !== digest || record.project?.name !== name) throw new Error('No matching pending purge');
        if (record.knownOperations?.includes(operationId)) throw new Error('Operation predates the pending purge');
        const result = await invoke(['operation', operationId, '--json'], signal, directory);
        let operation;
        try { operation = JSON.parse(result.stdout); } catch { throw new Error('Hostlier returned invalid operation status'); }
        if (operation.id !== operationId || operation.kind !== 'action' || operation.name !== name || operation.action !== 'delete' || operation.status !== 'succeeded' || operation.purge !== true) throw new Error('Controller did not confirm this permanent deletion');
        const inventory = await readInventory(signal, directory);
        if (inventory.applications.some(app => app.name === name)) throw new Error('Application still exists after alleged purge');
        await markRetired(directory, name);
      });
    },
    async create(input) {
      const { name, signal } = input;
      const directory = pathFor(name);
      return locked(directory, async () => {
        const project = await createProject(input);
        const metadata = { name, bundleDigest: digest, createDigest: createDigest(project) };
        await assertNoPending(directory);
        try { await readFile(join(directory, 'retired.json')); throw new Error('Purged instance name cannot be reused without a new identity'); }
        catch (error) { if (error.code !== 'ENOENT') throw error; }
        try { await readFile(join(directory, 'instance.json')); throw new Error('Instance already exists in the SDK store'); }
        catch (error) { if (error.code !== 'ENOENT') throw error; }
        const result = await apply(directory, project, 'deploy', signal);
        await finish(directory, await observed(name, signal, directory), metadata);
        return result;
      });
    },
    async ensure(input) {
      const { name, signal } = input;
      const directory = pathFor(name);
      return locked(directory, async () => {
        const project = await createProject(input);
        await assertNoPending(directory);
        try { await readFile(join(directory, 'retired.json')); throw new Error('Purged instance name cannot be reused without a new identity'); }
        catch (error) { if (error.code !== 'ENOENT') throw error; }
        let exists = true;
        try { await readFile(join(directory, 'instance.json')); }
        catch (error) { if (error.code === 'ENOENT') exists = false; else throw error; }
        let status;
        if (exists) {
          const saved = await load(name);
          if (saved.metadata.createDigest !== createDigest(project)) throw new Error('Requested instance project differs from the retained create intent; inspect it before changing desired state');
          status = await readStatus(name, signal, directory);
          if (!isDeepStrictEqual(confirmedSpec(status, name), saved.project)) throw new Error('Hostlier desired configuration changed outside this SDK; inspect and reconcile it before another change');
        } else {
          await apply(directory, project, 'deploy', signal);
          await finish(directory, await observed(name, signal, directory), { name, bundleDigest: digest, createDigest: createDigest(project) });
          status = await readStatus(name, signal, directory);
        }
        return { ...status, ready: ready(status) };
      });
    },
    async setEnvironment(name, changes, { signal } = {}) {
      const directory = pathFor(name);
      return locked(directory, async () => {
        await assertNoPending(directory);
        const { metadata, project } = await load(name);
        await assertCurrent(name, project, signal, directory);
        project.env = { ...project.env, ...environment(changes) };
        const result = await apply(directory, project, 'update', signal);
        delete metadata.createDigest;
        await finish(directory, await observed(name, signal, directory), metadata);
        return result;
      });
    },
    async setCompute(name, compute, { signal } = {}) {
      const directory = pathFor(name);
      return locked(directory, async () => {
        await assertNoPending(directory);
        const { metadata, project } = await load(name);
        await assertCurrent(name, project, signal, directory);
        const next = resources(compute);
        project.resources = next;
        const candidate = await validate(directory, project, signal);
        await rm(candidate, { force: true });
        await pending(directory, 'compute', project);
        const result = await invoke(['scale', name, '--cpu', next.cpu, '--memory', next.memory], signal, directory);
        delete metadata.createDigest;
        await finish(directory, await observed(name, signal, directory), metadata);
        return result;
      });
    },
    async expandSidecarVolume(name, sidecar, volume, size, { signal } = {}) {
      const directory = pathFor(name);
      return locked(directory, async () => {
        await assertNoPending(directory);
        const { metadata, project } = await load(name);
        await assertCurrent(name, project, signal, directory);
        const declared = project.sidecars?.[sidecar]?.volumes?.[volume];
        const oldBytes = volumeBytes(declared?.size);
        const newBytes = volumeBytes(size);
        if (oldBytes === undefined || newBytes === undefined || newBytes <= oldBytes) throw new Error('Sidecar volume must be declared and new size must be a valid expansion');
        declared.size = size;
        const result = await apply(directory, project, 'update', signal);
        delete metadata.createDigest;
        await finish(directory, await observed(name, signal, directory), metadata);
        return result;
      });
    },
    async status(name, { signal } = {}) { identifier(name); return invoke(['status', name, '--json'], signal); },
  };
}
