import { createHash, createHmac, timingSafeEqual } from 'node:crypto';
import type { IncomingMessage } from 'node:http';
import type { Principal } from './context.js';

export type Authenticator = (request: IncomingMessage) => Principal | null | Promise<Principal | null>;

export interface BearerTokenEntry {
  token?: string;
  tokenEnv?: string;
  principal: Principal;
}

export type BearerTokenAuthOptions =
  | { secret?: string; secretEnv?: string; principal?: Principal }
  | { tokens: ReadonlyArray<BearerTokenEntry> };

export interface BasicAuthUser {
  username: string;
  password?: string;
  passwordEnv?: string;
  principal?: Principal;
}

export type BasicAuthOptions =
  | { username: string; password?: string; passwordEnv?: string; principal?: Principal }
  | { users: ReadonlyArray<BasicAuthUser> };

export interface CookieSessionOptions {
  /** Direct signing secret (prefer secretEnv in deployed apps). */
  secret?: string;
  /** Environment variable holding the signing secret. */
  secretEnv?: string;
  /** Cookie name (default: 'minion_session'). */
  cookieName?: string;
  /** Session lifetime in seconds (default: 7 days). */
  ttlSeconds?: number;
  /** Explicit Secure attribute; defaults to true except on loopback HTTP dev origins. */
  secure?: boolean;
  /** SameSite policy (default: 'Lax'). */
  sameSite?: 'Lax' | 'Strict';
  /** Cookie path (default: process.env.MINION_BASE_PATH or '/'). */
  path?: string;
}

export interface CookieSessionCookieOptions {
  ttlSeconds?: number;
  path?: string;
  secure?: boolean;
}

export interface CookieSink {
  setCookie?: (headerValue: string) => void;
}

export interface CookieSessionManager {
  readonly cookieName: string;
  authenticate(request: IncomingMessage): Principal | null;
  createToken(principal: Principal, options?: { ttlSeconds?: number }): string;
  verifyToken(token: string): Principal | null;
  setCookieHeader(principal: Principal, options?: CookieSessionCookieOptions): string;
  clearCookieHeader(options?: Pick<CookieSessionCookieOptions, 'path' | 'secure'>): string;
  setSession(context: CookieSink, principal: Principal, options?: CookieSessionCookieOptions): void;
  clearSession(context: CookieSink, options?: Pick<CookieSessionCookieOptions, 'path' | 'secure'>): void;
}

const COOKIE_NAME_RE = /^[A-Za-z0-9!#$%&'*+\-.^_`|~]{1,64}$/;
const ENV_NAME_RE = /^[A-Z_][A-Z0-9_]{0,127}$/;
const DEFAULT_TTL_SECONDS = 7 * 24 * 60 * 60;
const MIN_TTL_SECONDS = 60;
const MAX_TTL_SECONDS = 365 * 24 * 60 * 60;

/** Compare two arbitrary strings in constant time by hashing to fixed-length digests. */
function safeStringEqual(left: string, right: string): boolean {
  const a = createHash('sha256').update(left, 'utf8').digest();
  const b = createHash('sha256').update(right, 'utf8').digest();
  return timingSafeEqual(a, b);
}

/** Validate and freeze a Principal so preset outputs match server invariants. */
function freezePrincipal(user: Principal): Principal {
  if (!user || typeof user.id !== 'string' || !user.id || user.id.length > 512) {
    throw new Error('Invalid authenticated principal');
  }
  const refs = [user.userRef, ...Object.values(user.serviceUserRefs ?? {})];
  if (refs.some(ref => ref !== undefined && (typeof ref !== 'string' || !ref || ref.length > 255))) {
    throw new Error('Invalid connected-user reference');
  }
  return Object.freeze({
    id: user.id,
    ...(user.userRef !== undefined ? { userRef: user.userRef } : {}),
    ...(user.serviceUserRefs !== undefined ? { serviceUserRefs: Object.freeze({ ...user.serviceUserRefs }) } : {}),
  });
}

/** Read a configured secret either directly or from a named environment variable. */
function resolveSecret(literal: string | undefined, envName: string | undefined): string | null {
  if (literal !== undefined) return literal.length > 0 ? literal : null;
  if (envName !== undefined) {
    const value = process.env[envName];
    return typeof value === 'string' && value.length > 0 ? value : null;
  }
  return null;
}

function assertEnvName(name: string | undefined, label: string): void {
  if (name !== undefined && !ENV_NAME_RE.test(name)) {
    throw new Error(`Invalid ${label} environment variable name`);
  }
}

function validateCookiePath(path: string): string {
  if (!path.startsWith('/') || /[\x00-\x1f\x7f;]/.test(path)) {
    throw new Error('Invalid cookie path');
  }
  return path;
}

function validateTtl(ttlSeconds: number | undefined, fallback: number): number {
  const value = ttlSeconds ?? fallback;
  if (!Number.isSafeInteger(value) || value < MIN_TTL_SECONDS || value > MAX_TTL_SECONDS) {
    throw new Error(`Session ttlSeconds must be an integer between ${MIN_TTL_SECONDS} and ${MAX_TTL_SECONDS}`);
  }
  return value;
}

function isLoopbackHttpOrigin(origin: string | undefined): boolean {
  if (!origin) return false;
  try {
    const parsed = new URL(origin);
    return parsed.protocol === 'http:' && (parsed.hostname === '127.0.0.1' || parsed.hostname === '[::1]' || parsed.hostname === '::1');
  } catch {
    return false;
  }
}

/** Parse one named cookie from an HTTP Cookie header without throwing on malformed input. */
function readCookie(header: string | undefined, name: string): string | null {
  if (!header) return null;
  for (const part of header.split(';')) {
    const idx = part.indexOf('=');
    if (idx <= 0) continue;
    if (part.slice(0, idx).trim() === name) {
      return part.slice(idx + 1).trim();
    }
  }
  return null;
}

/**
 * Constant-time Bearer token authenticator for single-operator or internal API Minion apps.
 * Fails closed when the configured secret or environment variable is absent or empty.
 */
export function bearerTokenAuth(options: BearerTokenAuthOptions): Authenticator {
  const entries: ReadonlyArray<{ token?: string; tokenEnv?: string; principal: Principal }> =
    'tokens' in options
      ? options.tokens.map(entry => {
          assertEnvName(entry.tokenEnv, 'tokenEnv');
          if (entry.token === undefined && entry.tokenEnv === undefined) {
            throw new Error('Each bearer token entry requires token or tokenEnv');
          }
          return { token: entry.token, tokenEnv: entry.tokenEnv, principal: freezePrincipal(entry.principal) };
        })
      : (() => {
          assertEnvName(options.secretEnv, 'secretEnv');
          if (options.secret === undefined && options.secretEnv === undefined) {
            throw new Error('bearerTokenAuth requires secret or secretEnv');
          }
          return [{
            token: options.secret,
            tokenEnv: options.secretEnv,
            principal: freezePrincipal(options.principal ?? { id: 'operator' }),
          }];
        })();

  if (!entries.length) throw new Error('bearerTokenAuth requires at least one token entry');

  return (request: IncomingMessage): Principal | null => {
    const raw = request.headers.authorization;
    if (typeof raw !== 'string') return null;
    const match = /^Bearer\s+(\S+)$/i.exec(raw.trim());
    if (!match) return null;
    const supplied = match[1]!;
    let matched: Principal | null = null;
    for (const entry of entries) {
      const expected = resolveSecret(entry.token, entry.tokenEnv);
      if (expected !== null && safeStringEqual(supplied, expected) && matched === null) {
        matched = entry.principal;
      }
    }
    return matched;
  };
}

/**
 * Constant-time HTTP Basic authenticator for simple single- or multi-user internal apps.
 * Fails closed when the configured password or environment variable is absent or empty.
 */
export function basicAuth(options: BasicAuthOptions): Authenticator {
  const users: ReadonlyArray<{ username: string; password?: string; passwordEnv?: string; principal: Principal }> =
    'users' in options
      ? options.users.map(user => {
          assertEnvName(user.passwordEnv, 'passwordEnv');
          if (!user.username || (user.password === undefined && user.passwordEnv === undefined)) {
            throw new Error('Each basicAuth user requires username and password or passwordEnv');
          }
          return {
            username: user.username,
            password: user.password,
            passwordEnv: user.passwordEnv,
            principal: freezePrincipal(user.principal ?? { id: user.username }),
          };
        })
      : (() => {
          assertEnvName(options.passwordEnv, 'passwordEnv');
          if (!options.username || (options.password === undefined && options.passwordEnv === undefined)) {
            throw new Error('basicAuth requires username and password or passwordEnv');
          }
          return [{
            username: options.username,
            password: options.password,
            passwordEnv: options.passwordEnv,
            principal: freezePrincipal(options.principal ?? { id: options.username }),
          }];
        })();

  if (!users.length) throw new Error('basicAuth requires at least one user');

  return (request: IncomingMessage): Principal | null => {
    const raw = request.headers.authorization;
    if (typeof raw !== 'string') return null;
    const match = /^Basic\s+([A-Za-z0-9+/=]+)$/i.exec(raw.trim());
    if (!match) return null;
    let decoded: string;
    try {
      decoded = Buffer.from(match[1]!, 'base64').toString('utf8');
    } catch {
      return null;
    }
    const colon = decoded.indexOf(':');
    if (colon <= 0) return null;
    const suppliedUser = decoded.slice(0, colon);
    const suppliedPass = decoded.slice(colon + 1);
    let matched: Principal | null = null;
    for (const user of users) {
      const expectedPass = resolveSecret(user.password, user.passwordEnv);
      const userOk = safeStringEqual(suppliedUser, user.username);
      const passOk = expectedPass !== null && safeStringEqual(suppliedPass, expectedPass);
      if (userOk && passOk && matched === null) {
        matched = user.principal;
      }
    }
    return matched;
  };
}

/**
 * Signed, HttpOnly cookie session preset for browser-backed Minion apps.
 * Uses HMAC-SHA256 with versioned tokens and explicit expiration; fails closed when unconfigured.
 */
export function cookieSessionAuth(options: CookieSessionOptions): CookieSessionManager {
  assertEnvName(options.secretEnv, 'secretEnv');
  if (options.secret === undefined && options.secretEnv === undefined) {
    throw new Error('cookieSessionAuth requires secret or secretEnv');
  }
  const cookieName = options.cookieName ?? 'minion_session';
  if (!COOKIE_NAME_RE.test(cookieName)) {
    throw new Error('Invalid cookieName');
  }
  const defaultTtl = validateTtl(options.ttlSeconds, DEFAULT_TTL_SECONDS);
  const sameSite = options.sameSite ?? 'Lax';
  if (sameSite !== 'Lax' && sameSite !== 'Strict') {
    throw new Error('sameSite must be Lax or Strict');
  }
  const configuredPath = options.path !== undefined ? validateCookiePath(options.path) : undefined;

  function signingKey(): Buffer | null {
    const secret = resolveSecret(options.secret, options.secretEnv);
    if (!secret) return null;
    const originScope = process.env.MINION_ORIGIN ?? '';
    const pathScope = resolvePath();
    return createHash('sha256')
      .update(`minion-cookie-session-v1\0${originScope}\0${pathScope}\0${cookieName}\0${secret}`, 'utf8')
      .digest();
  }

  function signPayload(key: Buffer, encodedPayload: string): string {
    return createHmac('sha256', key).update(`v1.${encodedPayload}`, 'utf8').digest('base64url');
  }

  function resolvePath(override?: string): string {
    if (override !== undefined) return validateCookiePath(override);
    if (configuredPath !== undefined) return configuredPath;
    const envBase = process.env.MINION_BASE_PATH;
    if (envBase && envBase.startsWith('/') && !/[\x00-\x1f\x7f;]/.test(envBase)) return envBase;
    return '/';
  }

  function resolveSecure(override?: boolean): boolean {
    if (override !== undefined) return override;
    if (options.secure !== undefined) return options.secure;
    return !isLoopbackHttpOrigin(process.env.MINION_ORIGIN);
  }

  function createToken(principal: Principal, tokenOptions?: { ttlSeconds?: number }): string {
    const key = signingKey();
    if (!key) throw new Error('Cookie session secret is not configured');
    const safe = freezePrincipal(principal);
    const ttl = validateTtl(tokenOptions?.ttlSeconds, defaultTtl);
    const payload = {
      id: safe.id,
      ...(safe.userRef !== undefined ? { userRef: safe.userRef } : {}),
      ...(safe.serviceUserRefs !== undefined ? { serviceUserRefs: safe.serviceUserRefs } : {}),
      exp: Math.floor(Date.now() / 1000) + ttl,
    };
    const encoded = Buffer.from(JSON.stringify(payload), 'utf8').toString('base64url');
    const signature = signPayload(key, encoded);
    return `v1.${encoded}.${signature}`;
  }

  function verifyToken(token: string): Principal | null {
    if (!token || token.length > 4096) return null;
    const key = signingKey();
    if (!key) return null;
    const parts = token.split('.');
    if (parts.length !== 3 || parts[0] !== 'v1' || !parts[1] || !parts[2]) return null;
    const expectedSig = signPayload(key, parts[1]);
    const suppliedBuf = Buffer.from(parts[2], 'utf8');
    const expectedBuf = Buffer.from(expectedSig, 'utf8');
    if (suppliedBuf.length !== expectedBuf.length || !timingSafeEqual(suppliedBuf, expectedBuf)) {
      return null;
    }
    try {
      const parsed = JSON.parse(Buffer.from(parts[1], 'base64url').toString('utf8')) as {
        id?: unknown;
        userRef?: unknown;
        serviceUserRefs?: unknown;
        exp?: unknown;
      };
      if (typeof parsed.exp !== 'number' || !Number.isFinite(parsed.exp) || parsed.exp <= Math.floor(Date.now() / 1000)) {
        return null;
      }
      if (parsed.serviceUserRefs !== undefined && (typeof parsed.serviceUserRefs !== 'object' || parsed.serviceUserRefs === null || Array.isArray(parsed.serviceUserRefs))) {
        return null;
      }
      return freezePrincipal({
        id: parsed.id as string,
        ...(parsed.userRef !== undefined ? { userRef: parsed.userRef as string } : {}),
        ...(parsed.serviceUserRefs !== undefined ? { serviceUserRefs: parsed.serviceUserRefs as Record<string, string> } : {}),
      });
    } catch {
      return null;
    }
  }

  function setCookieHeader(principal: Principal, cookieOptions?: CookieSessionCookieOptions): string {
    const ttl = validateTtl(cookieOptions?.ttlSeconds, defaultTtl);
    const token = createToken(principal, { ttlSeconds: ttl });
    const parts = [
      `${cookieName}=${token}`,
      `Path=${resolvePath(cookieOptions?.path)}`,
      `Max-Age=${ttl}`,
      'HttpOnly',
      `SameSite=${sameSite}`,
    ];
    if (resolveSecure(cookieOptions?.secure)) parts.push('Secure');
    return parts.join('; ');
  }

  function clearCookieHeader(cookieOptions?: Pick<CookieSessionCookieOptions, 'path' | 'secure'>): string {
    const parts = [
      `${cookieName}=`,
      `Path=${resolvePath(cookieOptions?.path)}`,
      'Max-Age=0',
      'HttpOnly',
      `SameSite=${sameSite}`,
    ];
    if (resolveSecure(cookieOptions?.secure)) parts.push('Secure');
    return parts.join('; ');
  }

  function setSession(context: CookieSink, principal: Principal, cookieOptions?: CookieSessionCookieOptions): void {
    if (!context.setCookie) throw new Error('Setting session cookies requires an HTTP action response');
    context.setCookie(setCookieHeader(principal, cookieOptions));
  }

  function clearSession(context: CookieSink, cookieOptions?: Pick<CookieSessionCookieOptions, 'path' | 'secure'>): void {
    if (!context.setCookie) throw new Error('Clearing session cookies requires an HTTP action response');
    context.setCookie(clearCookieHeader(cookieOptions));
  }

  return Object.freeze({
    cookieName,
    authenticate(request: IncomingMessage): Principal | null {
      const token = readCookie(request.headers.cookie, cookieName);
      return token ? verifyToken(token) : null;
    },
    createToken,
    verifyToken,
    setCookieHeader,
    clearCookieHeader,
    setSession,
    clearSession,
  });
}

/** Combine multiple authenticators in priority order (e.g. cookie session + bearer token). */
export function combineAuth(...authenticators: ReadonlyArray<Authenticator>): Authenticator {
  const list = [...authenticators];
  return async (request: IncomingMessage): Promise<Principal | null> => {
    for (const authenticate of list) {
      const user = await authenticate(request);
      if (user) return user;
    }
    return null;
  };
}
