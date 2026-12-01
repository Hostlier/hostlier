// Human-readable formatting for metrics, hashes, images, resource limits and OTLP values.
import {element} from './primitives.js';

const UUID_PATTERN = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const HEX_HASH_PATTERN = /^(?:sha256:)?[0-9a-f]{24,}$/i;

export function looksLikeHash(value) {
  if (typeof value !== 'string') return false;
  const trimmed = value.trim();
  return UUID_PATTERN.test(trimmed) || HEX_HASH_PATTERN.test(trimmed);
}

export function shortHash(value, length = 8) {
  if (!value) return '—';
  const text = String(value).trim();
  const stripped = text.startsWith('sha256:') ? text.slice(7) : text;
  if (UUID_PATTERN.test(stripped)) return stripped.slice(0, length);
  if (/^[0-9a-f]{24,}$/i.test(stripped)) return stripped.slice(0, length);
  return text;
}

// Render a hash/ID cleanly with the full value available on hover.
export function hashBadge(value, {prefix = '', length = 8} = {}) {
  if (!value) return element('span', 'muted', '—');
  const full = String(value).trim();
  if (!looksLikeHash(full)) return element('span', '', full);
  const label = (prefix ? prefix + ' ' : '') + shortHash(full, length);
  const node = element('span', 'hash-chip', label);
  node.title = full;
  return node;
}

// Format container images without dumping 64-character sha256 digests onto cards and tables.
export function formatImage(image, {compact = false} = {}) {
  if (!image) return {label: '—', full: ''};
  const full = String(image).trim();
  const [ref, digest] = full.split('@');
  const shortDigest = digest ? shortHash(digest, 8) : '';
  if (ref === 'hostlier.local/artifacts' || ref.endsWith('/artifacts')) {
    return {label: shortDigest ? `Local build · ${shortDigest}` : 'Local build', full};
  }
  const parts = ref.split('/').filter(Boolean);
  let repo = ref;
  if (compact) {
    repo = parts.at(-1) || ref;
  } else if (parts.length >= 3 && (parts[0].includes('.') || parts[0].includes(':'))) {
    repo = parts.slice(1).join('/');
  }
  if (shortDigest) return {label: `${repo} · ${shortDigest}`, full};
  return {label: repo, full};
}

export function imageNode(image, options = {}) {
  const {label, full} = formatImage(image, options);
  const node = element('span', 'image-label', label);
  if (full && full !== label) node.title = full;
  return node;
}

export function formatBytes(value) {
  if (value == null || !Number.isFinite(Number(value))) return '—';
  const num = Number(value);
  const abs = Math.abs(num);
  if (abs === 0) return '0 B';
  if (abs < 1024) return `${Math.round(num)} B`;
  const units = ['KiB', 'MiB', 'GiB', 'TiB'];
  let scaled = num / 1024;
  let index = 0;
  while (Math.abs(scaled) >= 1024 && index < units.length - 1) {
    scaled /= 1024;
    index++;
  }
  const decimals = Math.abs(scaled) >= 100 ? 0 : Math.abs(scaled) >= 10 ? 1 : 2;
  return `${scaled.toFixed(decimals)} ${units[index]}`;
}

export function formatBytesRate(bytesPerSec) {
  if (bytesPerSec == null || !Number.isFinite(bytesPerSec)) return '—';
  if (Math.abs(bytesPerSec) < 1) return '0 B/s';
  return `${formatBytes(bytesPerSec)}/s`;
}

export function formatCpu(cores) {
  if (cores == null || !Number.isFinite(Number(cores))) return '—';
  const value = Number(cores);
  if (value === 0) return '0 mCPU';
  if (Math.abs(value) < 0.1) return `${(value * 1000).toFixed(1)} mCPU`;
  if (Math.abs(value) < 1) return `${Math.round(value * 1000)} mCPU`;
  return `${value.toFixed(2)} cores`;
}

export function formatCount(value) {
  if (value == null || !Number.isFinite(Number(value))) return '—';
  const num = Number(value);
  const abs = Math.abs(num);
  if (abs >= 1e9) return `${(num / 1e9).toFixed(2)}B`;
  if (abs >= 1e6) return `${(num / 1e6).toFixed(2)}M`;
  if (abs >= 1e4) return `${(num / 1e3).toFixed(1)}K`;
  if (Number.isInteger(num)) return num.toLocaleString();
  return num.toFixed(2);
}

export function formatDuration(seconds) {
  if (seconds == null || !Number.isFinite(Number(seconds))) return '—';
  const total = Math.max(0, Number(seconds));
  if (total < 1) return `${Math.round(total * 1000)} ms`;
  if (total < 60) return `${total >= 10 ? Math.round(total) : total.toFixed(1)}s`;
  const days = Math.floor(total / 86400);
  const hours = Math.floor((total % 86400) / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const secs = Math.floor(total % 60);
  if (days > 0) return hours > 0 ? `${days}d ${hours}h` : `${days}d`;
  if (hours > 0) return minutes > 0 ? `${hours}h ${minutes}m` : `${hours}h`;
  return secs > 0 ? `${minutes}m ${secs}s` : `${minutes}m`;
}

export function formatPercent(ratio) {
  if (ratio == null || !Number.isFinite(ratio)) return '—';
  const pct = Math.max(0, ratio * 100);
  return pct >= 10 ? `${Math.round(pct)}%` : `${pct.toFixed(1)}%`;
}

export function formatTimeShort(value) {
  if (!value) return '—';
  const d = new Date(value);
  if (!Number.isFinite(d.getTime()) || d.getUTCFullYear() <= 2000) return 'Not received';
  return d.toLocaleTimeString([], {hour: '2-digit', minute: '2-digit', second: '2-digit'});
}

export function formatRelativeTime(value, now = Date.now()) {
  if (!value) return 'Not received';
  const t = new Date(value).getTime();
  if (!Number.isFinite(t) || new Date(t).getUTCFullYear() <= 2000) return 'Not received';
  const diff = Math.max(0, Math.floor((now - t) / 1000));
  if (diff < 5) return 'Just now';
  if (diff < 60) return `${diff}s ago`;
  if (diff < 3600) return `${Math.floor(diff / 60)}m ago`;
  if (diff < 86400) return `${Math.floor(diff / 3600)}h ago`;
  return `${Math.floor(diff / 86400)}d ago`;
}

// Parse Kubernetes/Hostlier memory strings such as "1Gi", "256Mi", "512M".
export function parseByteSize(value) {
  if (value == null || value === '') return null;
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  const match = String(value).trim().match(/^(\d+(?:\.\d+)?)\s*(Ki|Mi|Gi|Ti|K|M|G|T|B)?i?B?$/i);
  if (!match) return null;
  const amount = Number(match[1]);
  const unit = (match[2] || 'B').toLowerCase();
  const factors = {b: 1, k: 1000, m: 1e6, g: 1e9, t: 1e12, ki: 1024, mi: 1024 ** 2, gi: 1024 ** 3, ti: 1024 ** 4};
  return factors[unit] ? amount * factors[unit] : null;
}

// Parse CPU strings such as "0.5", "2", "500m".
export function parseCpuCores(value) {
  if (value == null || value === '') return null;
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  const str = String(value).trim();
  if (str.endsWith('m')) {
    const n = Number(str.slice(0, -1));
    return Number.isFinite(n) ? n / 1000 : null;
  }
  const n = Number(str);
  return Number.isFinite(n) ? n : null;
}

// Unwrap OTLP AnyValue objects ({stringValue: "receive"}) into plain display values.
export function unwrapOtlpValue(raw) {
  if (raw == null || typeof raw !== 'object') return raw;
  if ('stringValue' in raw) return raw.stringValue;
  if ('intValue' in raw) return raw.intValue;
  if ('doubleValue' in raw) return raw.doubleValue;
  if ('boolValue' in raw) return raw.boolValue;
  if ('bytesValue' in raw) return raw.bytesValue;
  if ('arrayValue' in raw && Array.isArray(raw.arrayValue?.values)) {
    return raw.arrayValue.values.map(unwrapOtlpValue).join(', ');
  }
  return JSON.stringify(raw);
}

export function flattenAttributes(attrs) {
  const out = {};
  for (const [key, value] of Object.entries(attrs || {})) {
    out[key] = unwrapOtlpValue(value);
  }
  return out;
}

// Format a clean workload identity label without screaming 36-char pod UUIDs or 64-char container IDs.
export function formatIdentity(identity, {omitApp = false, showInstance = false} = {}) {
  if (!identity) return 'Infrastructure';
  const parts = [];
  if (identity.application) {
    if (!omitApp) parts.push(identity.application);
    if (identity.component) parts.push(identity.component);
    else if (omitApp) parts.push('Pod');
  } else if (identity.node) {
    parts.push(`Server · ${identity.node}`);
  } else {
    parts.push('Infrastructure');
  }
  if (showInstance && identity.instance) {
    parts.push(shortHash(identity.instance, 8));
  }
  return parts.join(' / ');
}

// Render a CSP-safe SVG progress bar (no inline style attributes).
export function UsageBar(ratio, {tone = 'default', label = ''} = {}) {
  const clamped = Number.isFinite(ratio) ? Math.max(0, Math.min(1, ratio)) : 0;
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', '0 0 100 6');
  svg.setAttribute('preserveAspectRatio', 'none');
  svg.classList.add('usage-bar');
  if (tone !== 'default') svg.dataset.tone = tone;
  if (label) {
    svg.setAttribute('role', 'img');
    svg.setAttribute('aria-label', label);
  } else {
    svg.setAttribute('aria-hidden', 'true');
  }
  const track = document.createElementNS(svg.namespaceURI, 'rect');
  track.setAttribute('x', '0');
  track.setAttribute('y', '0');
  track.setAttribute('width', '100');
  track.setAttribute('height', '6');
  track.setAttribute('rx', '3');
  track.classList.add('usage-bar-track');
  const fill = document.createElementNS(svg.namespaceURI, 'rect');
  fill.setAttribute('x', '0');
  fill.setAttribute('y', '0');
  fill.setAttribute('width', String(Math.max(clamped > 0 ? 2 : 0, Math.round(clamped * 1000) / 10)));
  fill.setAttribute('height', '6');
  fill.setAttribute('rx', '3');
  fill.classList.add('usage-bar-fill');
  svg.append(track, fill);
  return svg;
}
