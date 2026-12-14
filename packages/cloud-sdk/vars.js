import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import YAML from 'yaml';

const execFileAsync = promisify(execFile);

const varNamePattern = /^[A-Za-z_][A-Za-z0-9_-]{0,127}$/;
const envNamePattern = /^[A-Za-z_][A-Za-z0-9_]*$/;
const allowedHostlierKeys = new Set(['server', 'host', 'domain', 'swarm', 'architecture']);
const allowedGitKeys = new Set(['sha', 'short_sha', 'branch', 'tag']);
const allowedTimeKeys = new Set(['utc', 'date', 'unix']);
const allowedVarTypes = new Set(['string', 'int', 'float', 'bool', 'list', 'map', 'any', 'yaml']);
const allowedVarSpecKeys = new Set(['description', 'type', 'required', 'secret', 'default']);

const intFields = new Set([
  'version', 'port', 'replicas', 'timeoutSeconds', 'idleTimeoutSeconds', 'graceSeconds',
  'minReplicas', 'maxReplicas', 'targetCPUUtilization', 'targetMemoryUtilization',
  'stabilizationWindowSeconds', 'scaleDownDelaySeconds', 'maxBodyBytes', 'maxHeaderBytes',
  'requestTimeoutSeconds', 'responseHeaderTimeoutSeconds', 'readHeaderTimeoutSeconds',
  'maxConcurrentStreams', 'maxRecvMsgBytes', 'maxSendMsgBytes', 'runAsUser', 'runAsGroup',
  'fsGroup', 'maxAttempts', 'initialDelaySeconds', 'periodSeconds',
]);
const uintFields = new Set(['mode']);
const boolFields = new Set([
  'stripPrefix', 'streaming', 'websocket', 'required', 'readOnly',
  'readOnlyRootFilesystem', 'allowPrivilegeEscalation', 'runAsNonRoot', 'privileged',
]);
const listFields = new Set(['command', 'args', 'exec', 'httpVersions', 'consumers', 'protocols', 'steps', 'methods', 'paths']);
const mapFields = new Set([
  'source', 'endpoint', 'endpoints', 'proxy', 'health', 'resources', 'requests', 'env',
  'secrets', 'volumes', 'configs', 'binds', 'networks', 'dependencies', 'bindings',
  'sidecars', 'cron', 'exports', 'shutdown', 'autoscaling', 'security', 'fused',
  'workflow', 'http', 'grpc', 'headers',
]);
const stringMapParents = new Set(['env', 'secrets', 'bindings', 'headers']);
const stringListParents = new Set(['command', 'args', 'exec', 'httpVersions', 'consumers', 'protocols']);
const stringFields = new Set([
  'name', 'image', 'route', 'swarm', 'kind', 'schedule', 'timeZone', 'workload',
  'exposure', 'protocol', 'primaryEndpoint', 'sleepAfter', 'cpu', 'memory', 'mount',
  'size', 'content', 'secret', 'file', 'path', 'method', 'url', 'body', 'type',
  'instance', 'storage', 'digest', 'package', 'upstreamServerName', 'namespaceImage',
  'dockerfile', 'context', 'archive', 'architecture', 'database',
]);

function isPlainObject(value) {
  return Boolean(value) && typeof value === 'object' && !Array.isArray(value);
}

export function envVarCandidates(name) {
  const exact = `HOSTLIER_VAR_${name}`;
  const normalized = `HOSTLIER_VAR_${name.replaceAll('-', '_').toUpperCase()}`;
  return normalized === exact ? [exact] : [exact, normalized];
}

export function validateVarMap(vars, label = 'vars') {
  if (vars === undefined) return {};
  if (!isPlainObject(vars)) throw new Error(`${label} must be an object mapping variable names to values`);
  const out = {};
  for (const [key, value] of Object.entries(vars)) {
    if (!varNamePattern.test(key)) throw new Error(`Invalid variable name ${key}`);
    if (value === undefined) continue;
    if (typeof value === 'string' && Buffer.byteLength(value) > 65536) throw new Error(`Variable ${key} exceeds 64 KiB`);
    out[key] = structuredClone(value);
  }
  return out;
}

function parseTemplateExpr(body) {
  if (!body || /[\s]/.test(body)) throw new Error('Invalid template expression');
  const dot = body.indexOf('.');
  if (dot <= 0 || dot === body.length - 1) throw new Error('Template expressions must use namespace.name');
  const namespace = body.slice(0, dot);
  const key = body.slice(dot + 1);
  if (namespace === 'var') {
    if (!varNamePattern.test(key)) throw new Error('Invalid variable name in template expression');
  } else if (namespace === 'env') {
    if (!envNamePattern.test(key)) throw new Error('Invalid environment variable name in template expression');
  } else if (namespace === 'hostlier') {
    if (!allowedHostlierKeys.has(key)) throw new Error(`Unsupported hostlier magic variable: hostlier.${key}`);
  } else if (namespace === 'git') {
    if (!allowedGitKeys.has(key)) throw new Error(`Unsupported git magic variable: git.${key}`);
  } else if (namespace === 'time') {
    if (!allowedTimeKeys.has(key)) throw new Error(`Unsupported time magic variable: time.${key}`);
  } else {
    throw new Error(`Unsupported template namespace: ${namespace}`);
  }
  return { namespace, key };
}

function parseTemplate(raw) {
  const segments = [];
  let literal = '';
  let hasExpr = false;
  let hadEscape = false;
  const flush = () => {
    if (literal) {
      segments.push({ isExpr: false, literal });
      literal = '';
    }
  };
  for (let i = 0; i < raw.length;) {
    if (raw.startsWith('$${{', i)) {
      literal += '${{';
      hadEscape = true;
      i += 4;
      continue;
    }
    if (raw.startsWith('${{', i)) {
      const end = raw.indexOf('}}', i + 3);
      if (end < 0) throw new Error('Unclosed template expression');
      const body = raw.slice(i + 3, end).trim();
      const { namespace, key } = parseTemplateExpr(body);
      flush();
      segments.push({ isExpr: true, namespace, key });
      hasExpr = true;
      i = end + 2;
      continue;
    }
    literal += raw[i];
    i += 1;
  }
  flush();
  return { segments, hasExpr, hadEscape };
}

function extractVarSpecs(project) {
  const specs = new Map();
  if (!Object.hasOwn(project, 'vars')) return specs;
  const raw = project.vars;
  delete project.vars;
  if (raw === null || raw === undefined) return specs;
  if (!isPlainObject(raw)) throw new Error('vars must be a mapping');
  const entries = Object.entries(raw);
  if (entries.length > 128) throw new Error('Too many declared variables');
  for (const [name, def] of entries) {
    if (!varNamePattern.test(name)) throw new Error(`Invalid variable name in vars: ${name}`);
    if (!isPlainObject(def)) {
      specs.set(name, {
        name,
        description: '',
        type: '',
        required: false,
        secret: false,
        hasDefault: def !== null && def !== undefined,
        defaultValue: def === null || def === undefined ? undefined : structuredClone(def),
      });
      continue;
    }
    for (const field of Object.keys(def)) {
      if (!allowedVarSpecKeys.has(field)) throw new Error(`Unknown field in variable declaration for ${name}`);
    }
    const spec = {
      name,
      description: '',
      type: '',
      required: false,
      secret: false,
      hasDefault: Object.hasOwn(def, 'default'),
      defaultValue: Object.hasOwn(def, 'default') ? structuredClone(def.default) : undefined,
    };
    if (Object.hasOwn(def, 'description')) {
      if (typeof def.description !== 'string' || def.description.length > 512) throw new Error('Variable description must be a string');
      spec.description = def.description;
    }
    if (Object.hasOwn(def, 'type')) {
      if (typeof def.type !== 'string' || !allowedVarTypes.has(def.type)) throw new Error(`Unsupported variable type for ${name}`);
      spec.type = def.type;
    }
    if (Object.hasOwn(def, 'required')) {
      if (typeof def.required !== 'boolean') throw new Error('Variable required must be true or false');
      spec.required = def.required;
    }
    if (Object.hasOwn(def, 'secret')) {
      if (typeof def.secret !== 'boolean') throw new Error('Variable secret must be true or false');
      spec.secret = def.secret;
    }
    if (spec.required && spec.hasDefault) throw new Error(`Variable ${name} cannot set both required and default`);
    specs.set(name, spec);
  }
  return specs;
}

function fieldKind(path) {
  if (path.length === 0) return 'any';
  const last = path[path.length - 1];
  const parent = path.length >= 2 ? path[path.length - 2] : undefined;
  if (typeof last === 'number') {
    return typeof parent === 'string' && stringListParents.has(parent) ? 'string' : 'any';
  }
  if (typeof parent === 'string' && stringMapParents.has(parent)) return 'string';
  if (uintFields.has(last)) return 'uint';
  if (intFields.has(last)) return 'int';
  if (boolFields.has(last)) return 'bool';
  if (listFields.has(last)) return 'list';
  if (mapFields.has(last)) return 'map';
  if (stringFields.has(last)) return 'string';
  return 'any';
}

function parseInteger(value, unsigned, label) {
  let n;
  if (typeof value === 'number') {
    if (!Number.isSafeInteger(value)) throw new Error(`Variable ${label} must be an integer`);
    n = value;
  } else if (typeof value === 'string') {
    const trimmed = value.trim();
    if (/^[+-]?0[0-7]+$/.test(trimmed)) {
      const sign = trimmed.startsWith('-') ? -1 : 1;
      const digits = trimmed.replace(/^[+-]?0/, '');
      n = sign * Number.parseInt(digits, 8);
    } else if (/^[+-]?0o[0-7]+$/i.test(trimmed)) {
      const sign = trimmed.startsWith('-') ? -1 : 1;
      const digits = trimmed.replace(/^[+-]?0o/i, '');
      n = sign * Number.parseInt(digits, 8);
    } else if (/^[+-]?0x[0-9a-f]+$/i.test(trimmed)) {
      const sign = trimmed.startsWith('-') ? -1 : 1;
      const digits = trimmed.replace(/^[+-]?0x/i, '');
      n = sign * Number.parseInt(digits, 16);
    } else if (/^[+-]?\d+$/.test(trimmed)) {
      n = Number.parseInt(trimmed, 10);
    } else {
      throw new Error(`Variable ${label} must be an integer`);
    }
    if (!Number.isSafeInteger(n)) throw new Error(`Variable ${label} must be an integer`);
  } else {
    throw new Error(`Variable ${label} must be an integer`);
  }
  if (unsigned && n < 0) throw new Error(`Variable ${label} must be a non-negative integer`);
  return n;
}

function parseFloatValue(value, label) {
  let n;
  if (typeof value === 'number') n = value;
  else if (typeof value === 'string' && value.trim() !== '') n = Number(value.trim());
  else throw new Error(`Variable ${label} must be a finite number`);
  if (!Number.isFinite(n)) throw new Error(`Variable ${label} must be a finite number`);
  return n;
}

function parseBoolValue(value, label) {
  if (typeof value === 'boolean') return value;
  if (typeof value === 'string') {
    const lower = value.trim().toLowerCase();
    if (lower === 'true') return true;
    if (lower === 'false') return false;
  }
  throw new Error(`Variable ${label} must be true or false`);
}

function parseBoundedYAML(raw, label) {
  if (Buffer.byteLength(raw) > 65536) throw new Error(`Variable ${label} exceeds 64 KiB`);
  const doc = YAML.parseDocument(raw, { uniqueKeys: true, strict: true });
  if (doc.errors.length || doc.warnings.length) throw new Error(`Variable ${label} contains invalid YAML`);
  return doc.toJS({ maxAliasCount: 0 });
}

function parseListValue(value, label) {
  if (Array.isArray(value)) return structuredClone(value);
  if (typeof value === 'string') {
    const parsed = parseBoundedYAML(value, label);
    if (Array.isArray(parsed)) return parsed;
  }
  throw new Error(`Variable ${label} must be a list`);
}

function parseMapValue(value, label) {
  if (isPlainObject(value)) return structuredClone(value);
  if (typeof value === 'string') {
    const parsed = parseBoundedYAML(value, label);
    if (isPlainObject(parsed)) return parsed;
  }
  throw new Error(`Variable ${label} must be a map`);
}

function valueAsString(value, label) {
  if (value === null || value === undefined) return '';
  if (typeof value === 'string') return value;
  if (typeof value === 'number' || typeof value === 'boolean') return String(value);
  throw new Error(`Variable ${label} cannot be formatted as a string`);
}

function coerceValue(value, declaredType, targetKind, inSecrets, label) {
  if (inSecrets && targetKind === 'string') return valueAsString(value, label);
  let resolved = value;
  const kind = declaredType || targetKind;
  switch (kind) {
    case 'string':
      resolved = valueAsString(value, label);
      break;
    case 'int':
      resolved = parseInteger(value, false, label);
      break;
    case 'uint':
      resolved = parseInteger(value, true, label);
      break;
    case 'float':
      resolved = parseFloatValue(value, label);
      break;
    case 'bool':
      resolved = parseBoolValue(value, label);
      break;
    case 'list':
      resolved = parseListValue(value, label);
      break;
    case 'map':
      resolved = parseMapValue(value, label);
      break;
    default:
      resolved = structuredClone(value);
      break;
  }
  // String destinations (such as env.* or route) must receive strings even for typed non-string vars.
  if (targetKind === 'string') return valueAsString(resolved, label);
  return resolved;
}

/**
 * Expands ${{ var.NAME }} and built-in magic variables across a cloned project object.
 * Returns metadata indicating which route fields were populated by template expressions.
 */
export async function expandProjectVars(project, options = {}) {
  const specs = extractVarSpecs(project);
  const explicit = validateVarMap(options.vars, 'vars');
  const env = options.env ?? process.env;
  const now = options.now ? new Date(options.now()) : new Date();
  const cache = new Map();
  const resolving = new Set();
  const gitCache = new Map();
  let domainCache = options.domain;
  let hasDomainCache = typeof options.domain === 'string' && options.domain.length > 0;
  let defaultDepth = 0;
  const expandedRoutes = new Set();

  async function resolveGit(key) {
    if (gitCache.has(key)) return gitCache.get(key);
    const cwd = options.bundleDirectory;
    if (!cwd) throw new Error(`Magic variable git.${key} requires a bundle directory`);
    const argsByKey = {
      sha: ['rev-parse', 'HEAD'],
      short_sha: ['rev-parse', '--short=7', 'HEAD'],
      branch: ['rev-parse', '--abbrev-ref', 'HEAD'],
      tag: ['describe', '--tags', '--exact-match'],
    };
    try {
      const { stdout } = await execFileAsync('git', ['-C', cwd, ...argsByKey[key]], { signal: options.signal });
      const value = stdout.trim();
      if (!value) throw new Error('empty');
      gitCache.set(key, value);
      return value;
    } catch {
      throw new Error(`Magic variable git.${key} requires a git repository with matching commit metadata`);
    }
  }

  async function resolveBuiltin(namespace, key) {
    if (namespace === 'env') {
      if (!Object.hasOwn(env, key) || env[key] === undefined) throw new Error(`Missing environment variable ${key}`);
      const value = String(env[key]);
      if (Buffer.byteLength(value) > 65536) throw new Error(`Environment variable ${key} exceeds 64 KiB`);
      return value;
    }
    if (namespace === 'time') {
      if (key === 'utc') return now.toISOString().replace(/\.\d{3}Z$/, 'Z');
      if (key === 'date') return now.toISOString().slice(0, 10);
      if (key === 'unix') return Math.floor(now.getTime() / 1000);
    }
    if (namespace === 'git') return resolveGit(key);
    if (namespace === 'hostlier') {
      if (key === 'server') {
        if (!options.server) throw new Error('Magic variable hostlier.server requires a configured server profile');
        return options.server;
      }
      if (key === 'host') return options.host || 'local';
      if (key === 'swarm') {
        if (!options.swarm) throw new Error('Magic variable hostlier.swarm requires a configured swarm');
        return options.swarm;
      }
      if (key === 'architecture') {
        if (!options.architecture) throw new Error('Magic variable hostlier.architecture requires a configured architecture');
        return options.architecture;
      }
      if (key === 'domain') {
        if (hasDomainCache) return domainCache;
        if (typeof options.resolveDomain === 'function') {
          const domain = await options.resolveDomain();
          if (typeof domain === 'string' && domain) {
            domainCache = domain;
            hasDomainCache = true;
            return domain;
          }
        }
        throw new Error('Magic variable hostlier.domain requires domain option or controller domain discovery');
      }
    }
    throw new Error(`Unsupported magic variable: ${namespace}.${key}`);
  }

  async function resolveVar(name, allowSecret) {
    if (cache.has(name)) return cache.get(name);
    if (resolving.has(name)) throw new Error(`Circular variable reference involving ${name}`);
    const spec = specs.get(name);
    if (Object.hasOwn(explicit, name)) {
      const value = structuredClone(explicit[name]);
      cache.set(name, value);
      return value;
    }
    for (const candidate of envVarCandidates(name)) {
      if (Object.hasOwn(env, candidate) && env[candidate] !== undefined) {
        const value = String(env[candidate]);
        if (Buffer.byteLength(value) > 65536) throw new Error(`Variable ${name} exceeds 64 KiB`);
        cache.set(name, value);
        return value;
      }
    }
    if (spec?.hasDefault) {
      if (defaultDepth >= 8) throw new Error('Variable default nesting exceeds limit');
      resolving.add(name);
      defaultDepth += 1;
      try {
        const expanded = await expandValue(structuredClone(spec.defaultValue), [], false, Boolean(spec.secret || allowSecret));
        cache.set(name, expanded);
        return expanded;
      } finally {
        resolving.delete(name);
        defaultDepth -= 1;
      }
    }
    const candidates = envVarCandidates(name);
    throw new Error(`Missing required variable ${name} (pass vars.${name} or set ${candidates[candidates.length - 1]})`);
  }

  async function resolveExpr(namespace, key, allowSecret) {
    if (namespace === 'var') {
      const spec = specs.get(key);
      if (spec?.secret && !allowSecret) throw new Error(`Secret variable ${key} can only be referenced in secrets`);
      const value = await resolveVar(key, allowSecret);
      return { value, spec };
    }
    const value = await resolveBuiltin(namespace, key);
    return { value, spec: undefined };
  }

  function recordRouteExpansion(path) {
    if (path.length === 1 && path[0] === 'route') expandedRoutes.add('primary');
    if (path.length === 2 && path[0] === 'endpoint' && path[1] === 'route') expandedRoutes.add('primary');
    if (path.length === 3 && path[0] === 'endpoints' && path[2] === 'route') expandedRoutes.add(`endpoint:${path[1]}`);
  }

  async function expandString(raw, path, inSecrets, allowSecret) {
    if (!raw.includes('${{')) return raw;
    const { segments, hasExpr, hadEscape } = parseTemplate(raw);
    if (!hasExpr) return segments.map(segment => segment.literal).join('');
    recordRouteExpansion(path);
    if (segments.length === 1 && segments[0].isExpr && !hadEscape) {
      const { namespace, key } = segments[0];
      const { value, spec } = await resolveExpr(namespace, key, allowSecret);
      const label = `${namespace}.${key}`;
      return coerceValue(value, spec?.type ?? '', fieldKind(path), inSecrets, label);
    }
    let out = '';
    for (const segment of segments) {
      if (!segment.isExpr) {
        out += segment.literal;
        continue;
      }
      const { value, spec } = await resolveExpr(segment.namespace, segment.key, allowSecret);
      const label = `${segment.namespace}.${segment.key}`;
      const checked = spec?.type ? coerceValue(value, spec.type, 'any', false, label) : value;
      out += valueAsString(checked, label);
      if (Buffer.byteLength(out) > 65536) throw new Error('Expanded value exceeds 64 KiB');
    }
    return out;
  }

  async function expandValue(value, path, inSecrets, allowSecret) {
    if (typeof value === 'string') return expandString(value, path, inSecrets, allowSecret);
    if (Array.isArray(value)) {
      const out = [];
      for (let i = 0; i < value.length; i += 1) {
        out.push(await expandValue(value[i], [...path, i], inSecrets, allowSecret));
      }
      return out;
    }
    if (isPlainObject(value)) {
      const atProject = path.length === 0 || (path.length === 2 && path[0] === 'sidecars');
      const out = {};
      for (const [rawKey, rawVal] of Object.entries(value)) {
        const key = rawKey.includes('${{') ? valueAsString(await expandString(rawKey, [''], false, false), rawKey) : rawKey;
        if (key === '__proto__' || key === 'constructor' || key === 'prototype') {
          throw new Error(`Unsafe project key ${key}`);
        }
        const childInSecrets = inSecrets || (atProject && key === 'secrets');
        const childAllowSecret = allowSecret || childInSecrets;
        out[key] = await expandValue(rawVal, [...path, key], childInSecrets, childAllowSecret);
      }
      return out;
    }
    return value;
  }

  const expanded = await expandValue(project, [], false, false);
  for (const [name, spec] of [...specs.entries()].sort(([a], [b]) => a.localeCompare(b))) {
    if (spec.required) await resolveVar(name, spec.secret);
  }
  return { project: expanded, expandedRoutes };
}
