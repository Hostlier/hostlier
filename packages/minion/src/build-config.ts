import { realpath, stat } from 'node:fs/promises';
import { dirname, isAbsolute, relative, resolve, sep } from 'node:path';
import type { BuildOptions } from './build.js';

export interface ResolveBuildConfigOptions {
  /** Permit an explicit CLI-supplied --outdir outside the project root (e.g. Hostlier staging dirs). */
  allowExternalOutdir?: boolean;
}

/** Resolve a path and verify that neither lexical traversal nor symlinks escape the project root. */
export async function confineProjectPath(root: string, target: string, label: string): Promise<string> {
  if (typeof target !== 'string' || !target || target.includes('\0')) {
    throw new Error(`Invalid ${label} path`);
  }
  const canonicalRoot = await canonicalPath(resolve(root));
  const candidate = isAbsolute(target) ? resolve(target) : resolve(canonicalRoot, target);
  const canonicalTarget = await canonicalPath(candidate);
  const rel = relative(canonicalRoot, canonicalTarget);
  if (rel === '..' || rel.startsWith('..' + sep) || isAbsolute(rel)) {
    throw new Error(`${label} must stay inside the project directory`);
  }
  return resolve(root, rel);
}

/** Resolve symlinks on the deepest existing ancestor so non-existent output paths are also checked safely. */
async function canonicalPath(target: string): Promise<string> {
  const tail: string[] = [];
  let current = resolve(target);
  while (true) {
    try {
      const resolved = await realpath(current);
      return tail.length ? resolve(resolved, ...tail.reverse()) : resolved;
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== 'ENOENT') throw error;
      const parent = dirname(current);
      if (parent === current) return resolve(current, ...tail.reverse());
      tail.push(current.slice(parent.endsWith(sep) ? parent.length : parent.length + 1));
      current = parent;
    }
  }
}

/** Resolve authored paths relative to the app, independent of the invoking command's cwd. */
export async function resolveBuildConfig(
  root: string,
  config: Partial<BuildOptions>,
  options: ResolveBuildConfigOptions = {},
): Promise<BuildOptions> {
  let entry = config.entry;
  if (entry === undefined) {
    for (const candidate of ['app.ts', 'src/app.ts', 'app.tsx', 'src/app.tsx']) {
      if (await stat(resolve(root, candidate)).then(info => info.isFile(), () => false)) {
        entry = candidate;
        break;
      }
    }
  }
  if (typeof entry !== 'string' || !entry) throw new Error('Set entry in minion.json to the server entry file');
  const resolvedEntry = await confineProjectPath(root, entry, 'entry');
  const rawOutdir = config.outdir || 'build';
  const resolvedOutdir = options.allowExternalOutdir
    ? resolve(root, rawOutdir)
    : await confineProjectPath(root, rawOutdir, 'outdir');
  const resolvedTypes = await confineProjectPath(root, config.typesDirectory ?? '.minion', 'typesDirectory');
  return {
    ...config,
    name: config.name ?? 'minion',
    entry: resolvedEntry,
    outdir: resolvedOutdir,
    typesDirectory: resolvedTypes,
    ui: config.ui && {
      ...config.ui,
      entry: await confineProjectPath(root, config.ui.entry, 'ui.entry'),
      load: config.ui.load ? await confineProjectPath(root, config.ui.load, 'ui.load') : undefined,
    },
  };
}
