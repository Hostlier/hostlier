import { createHash, createHmac } from 'node:crypto';
import { open } from 'node:fs/promises';
import { controllerOrigin } from './controller.js';

const exportName = '[a-z][a-z0-9-]{0,62}';
const davPath = new RegExp(`^/memory/webdav/${exportName}/${exportName}/$`);
const s3Path = new RegExp(`^/memory/s3/${exportName}$`);
const bucketName = new RegExp(`^${exportName}$`);
const hash = value => createHash('sha256').update(value).digest('hex');
const emptyPayload = hash('');

function keyPart(value) { return encodeURIComponent(value).replace(/[!'()*]/g, char => '%' + char.charCodeAt(0).toString(16).toUpperCase()); }

function memoryFilePath(file) {
  const parts = typeof file === 'string' ? file.split('/') : [];
  if (!parts.length || parts.some(part => !part || part === '.' || part === '..' || /[\\\0]/.test(part))) throw new Error('Use a file path relative to the memory export');
  return parts.map(keyPart).join('/');
}

function s3ReadHeaders(url, key, secret) {
  const timestamp = new Date().toISOString().replace(/[:-]|\.\d{3}/g, '');
  const date = timestamp.slice(0, 8);
  const scope = `${date}/us-east-1/s3/aws4_request`;
  const headers = 'host;x-amz-content-sha256;x-amz-date';
  const canonical = ['GET', url.pathname, '', `host:${url.host}\nx-amz-content-sha256:${emptyPayload}\nx-amz-date:${timestamp}\n`, headers, emptyPayload].join('\n');
  const signingKey = [date, 'us-east-1', 's3', 'aws4_request'].reduce((key, part) => createHmac('sha256', key).update(part).digest(), Buffer.from('AWS4' + secret));
  const signature = createHmac('sha256', signingKey).update(['AWS4-HMAC-SHA256', timestamp, scope, hash(canonical)].join('\n')).digest('hex');
  return {
    authorization: `AWS4-HMAC-SHA256 Credential=${key}/${scope}, SignedHeaders=${headers}, Signature=${signature}`,
    'x-amz-content-sha256': emptyPayload,
    'x-amz-date': timestamp,
  };
}

/** Open a read client for one export using an existing memory grant. */
export async function openHostlierMemory({ grantFile, controllerUrl, protocol = 'webdav', allowInsecureLocalhost = false } = {}) {
  const file = await open(grantFile, 'r');
  let grant;
  try {
    const info = await file.stat();
    if (!info.isFile() || info.mode & 0o077 || info.size > 8192) throw new Error('Hostlier memory grant must be a private regular file');
    try { grant = JSON.parse(await file.readFile('utf8')); } catch { throw new Error('Invalid Hostlier memory grant'); }
  } finally { await file.close(); }
  if (!grant || typeof grant !== 'object') throw new Error('Invalid Hostlier memory grant');
  const origin = controllerOrigin(grant.controller ?? controllerUrl, allowInsecureLocalhost);
  if (controllerUrl !== undefined && controllerOrigin(controllerUrl, allowInsecureLocalhost) !== origin) throw new Error('Memory grant belongs to another controller');
  let base, headers;
  if (protocol === 'webdav') {
    if (typeof grant.webdavPath !== 'string' || !davPath.test(grant.webdavPath) || !/^[a-zA-Z0-9_-]+$/.test(grant.username ?? '') || typeof grant.password !== 'string' || !grant.password) throw new Error('Invalid Hostlier WebDAV grant');
    base = grant.webdavPath;
    const authorization = 'Basic ' + Buffer.from(grant.username + ':' + grant.password).toString('base64');
    headers = () => ({ authorization });
  } else if (protocol === 's3') {
    if (typeof grant.s3EndpointPath !== 'string' || !s3Path.test(grant.s3EndpointPath) || typeof grant.bucket !== 'string' || !bucketName.test(grant.bucket) || grant.region !== 'us-east-1' || !/^[a-zA-Z0-9_-]+$/.test(grant.accessKeyId ?? '') || typeof grant.secretAccessKey !== 'string' || !grant.secretAccessKey) throw new Error('Invalid Hostlier S3 grant');
    base = `${grant.s3EndpointPath}/${grant.bucket}/`;
    headers = url => s3ReadHeaders(url, grant.accessKeyId, grant.secretAccessKey);
  } else {
    throw new Error('Memory protocol must be webdav or s3');
  }
  async function readResponse(path, signal) {
    const url = new URL(origin + base + memoryFilePath(path));
    const response = await fetch(url, { headers: headers(url), redirect: 'manual', signal });
    if (response.status !== 200) {
      await response.body?.cancel().catch(() => {});
      throw Object.assign(new Error(`Hostlier memory read failed (HTTP ${response.status})`), { status: response.status });
    }
    return response;
  }
  return {
    async openFile(path, { signal } = {}) { return (await readResponse(path, signal)).body; },
    async readFile(path, { signal } = {}) { return Buffer.from(await (await readResponse(path, signal)).arrayBuffer()); },
  };
}
