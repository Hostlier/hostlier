package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

const goFunctionDockerfile = `FROM scratch
COPY function /function
EXPOSE 8080
ENTRYPOINT ["/function"]
`

const minionFunctionDockerfile = `FROM node:24-slim
WORKDIR /app
COPY . .
ENV PORT=8080
EXPOSE 8080
CMD ["node", "/app/server.mjs"]
`

const minionFunctionServerTemplate = `import http from "node:http";
import * as userMod from __ENTRY__;

const port = Number(process.env.PORT || 8080);
const maxBodyBytes = 1024 * 1024;
const rawBase = (process.env.FUNCTION_BASE_PATH || process.env.MINION_BASE_PATH || "").trim();
const basePath = rawBase && rawBase !== "/" ? ("/" + rawBase.replace(/^\/+|\/+$/g, "")) : "";
const handler = userMod.default || userMod.handler || userMod.fetch;

if (typeof handler !== "function") {
  throw new Error("Function entry must export a default or named handler function");
}

function readBody(req) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    let size = 0;
    req.on("data", (chunk) => {
      size += chunk.length;
      if (size > maxBodyBytes) {
        reject(Object.assign(new Error("request body too large"), { status: 413 }));
        req.destroy();
        return;
      }
      chunks.push(chunk);
    });
    req.on("end", () => resolve(Buffer.concat(chunks)));
    req.on("error", reject);
  });
}

const server = http.createServer(async (req, res) => {
  const url = new URL(req.url || "/", "http://127.0.0.1");
  if ((req.method === "GET" || req.method === "HEAD") && (url.pathname === "/healthz" || (basePath && url.pathname === basePath + "/healthz"))) {
    res.writeHead(200, { "content-type": "application/json" });
    res.end(req.method === "HEAD" ? undefined : "{\"ok\":true}\n");
    return;
  }
  try {
    const body = await readBody(req);
    const request = new Request(url.toString(), {
      method: req.method,
      headers: req.headers,
      body: req.method === "GET" || req.method === "HEAD" || body.length === 0 ? undefined : body,
    });
    const out = await handler(request);
    if (out instanceof Response) {
      const headers = {};
      out.headers.forEach((v, k) => { headers[k] = v; });
      res.writeHead(out.status, headers);
      res.end(Buffer.from(await out.arrayBuffer()));
      return;
    }
    res.writeHead(200, { "content-type": "application/json" });
    res.end(JSON.stringify(out === undefined ? { ok: true } : out) + "\n");
  } catch (err) {
    const status = err && typeof err.status === "number" ? err.status : 500;
    res.writeHead(status, { "content-type": "application/json" });
    res.end(JSON.stringify({ error: status === 413 ? "request body too large" : "internal error" }) + "\n");
  }
});

server.listen(port, "0.0.0.0");
for (const sig of ["SIGTERM", "SIGINT"]) {
  process.on(sig, () => server.close(() => process.exit(0)));
}
`

// prepareFunctionSource packages zero-Dockerfile Go or Minion function entries into container images.
func (s *session) prepareFunctionSource(p model.Project) (model.Project, error) {
	// Skip ordinary image, container and workflow sources.
	if p.Source == nil || p.Source.Function == nil {
		return p, nil
	}
	fn := *p.Source.Function
	// Validate function runtime and entry syntax before touching any toolchain.
	if err := config.ValidateFunctionSource(fn); err != nil {
		return p, err
	}
	rt := strings.ToLower(strings.TrimSpace(fn.Runtime))
	// Container runtime lowers onto existing image or Dockerfile preparation.
	if rt == "container" {
		return s.lowerContainerFunctionSource(p, fn)
	}
	return s.packageManagedFunction(p, rt, fn)
}

// lowerContainerFunctionSource adapts runtime: container entries onto standard image/container sources.
func (s *session) lowerContainerFunctionSource(p model.Project, fn model.FunctionSource) (model.Project, error) {
	root := filepath.Dir(s.projectPath())
	candidate := fn.Entry
	// Resolve relative paths against the manifest directory when probing for a local build context.
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	info, err := os.Stat(candidate)
	// Treat an existing local directory as a Docker build context; otherwise treat entry as an image ref.
	if err == nil && info.IsDir() {
		p.Source = &model.Source{Container: &model.ContainerSource{Context: fn.Entry, Architecture: fn.Architecture}}
		return p, nil
	}
	p.Source = &model.Source{Image: fn.Entry}
	return p, nil
}

// packageManagedFunction compiles or wraps a Go/Minion handler and uploads its verified image.
func (s *session) packageManagedFunction(p model.Project, rt string, fn model.FunctionSource) (model.Project, error) {
	arch, err := s.resolveContainerArchitecture(fn.Architecture)
	// Target Linux architecture must be known before cross-compiling or building.
	if err != nil {
		return p, err
	}
	root := filepath.Dir(s.projectPath())
	entryPath, err := resolveConfinedEntry(root, fn.Entry)
	// Reject missing or escaping source entries before creating temporary build contexts.
	if err != nil {
		return p, err
	}
	dir, err := os.MkdirTemp("", "hostlier-function-")
	// Private build directories prevent cross-invocation collisions.
	if err != nil {
		return p, err
	}
	defer os.RemoveAll(dir)
	// Generate the minimal zero-Dockerfile build context for the chosen runtime.
	if err := s.populateFunctionContext(rt, root, fn.Entry, entryPath, arch, dir); err != nil {
		return p, err
	}
	receipt, err := s.prepareContainer(model.ContainerSource{Context: dir, Architecture: arch})
	// Abort deployment if container packaging or verified upload failed.
	if err != nil {
		return p, err
	}
	p.Image = receipt.Image
	p.Source = &model.Source{Image: receipt.Image}
	return p, nil
}

// populateFunctionContext builds a Go static binary or writes a Node 24 Minion wrapper context.
func (s *session) populateFunctionContext(rt, root, rawEntry, entryPath, arch, dir string) error {
	// Go functions cross-compile a static Linux binary into a FROM scratch image.
	if rt == "go" {
		binaryPath := filepath.Join(dir, "function")
		// Compile statically so FROM scratch requires zero shared libraries.
		if err := buildGoFunctionBinary(s.ctx, root, rawEntry, arch, binaryPath, s.errOut); err != nil {
			return err
		}
		return writeGoFunctionContext(dir)
	}
	return writeMinionFunctionContext(root, entryPath, dir)
}

// buildGoFunctionBinary cross-compiles a local Go function package for linux/<arch>.
func buildGoFunctionBinary(ctx context.Context, projectRoot, entry, arch, outputPath string, logOut io.Writer) error {
	target := filepath.ToSlash(filepath.Clean(strings.TrimSpace(entry)))
	if target != "." && !strings.HasPrefix(target, "./") {
		target = "./" + target
	}
	fmt.Fprintf(logOut, "Building Go function %s for linux/%s\n", target, arch)
	cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-ldflags=-s -w", "-o", outputPath, "--", target)
	cmd.Dir = projectRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	cmd.Stdout, cmd.Stderr = logOut, logOut
	// Preserve build errors without falling back to any stale artifact.
	if err := cmd.Run(); err != nil {
		return model.Err("FUNCTION_BUILD", "Go function build failed; inspect compiler output above")
	}
	return nil
}

// writeGoFunctionContext writes a minimal FROM scratch Dockerfile for a compiled Go function binary.
func writeGoFunctionContext(dir string) error {
	return os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(goFunctionDockerfile), 0o600)
}

// writeMinionFunctionContext writes a minimal Node 24 wrapper and Dockerfile for a TS/JS handler.
func writeMinionFunctionContext(projectRoot, entryPath, dir string) error {
	baseName := filepath.Base(entryPath)
	// Avoid clobbering the user's handler when it is named server.mjs.
	handlerName := baseName
	if handlerName == "server.mjs" {
		handlerName = "_hostlier_handler.mjs"
	}
	// Copy the user's handler file into the generated container build context.
	if err := copyRegularFile(entryPath, filepath.Join(dir, handlerName)); err != nil {
		return err
	}
	pkgPath := filepath.Join(projectRoot, "package.json")
	// Copy an optional project package.json so ESM type and metadata carry through.
	if info, err := os.Stat(pkgPath); err == nil && info.Mode().IsRegular() {
		// Propagate read/write failures if package.json exists but cannot be copied.
		if err := copyRegularFile(pkgPath, filepath.Join(dir, "package.json")); err != nil {
			return err
		}
	}
	entryLiteral, err := json.Marshal("./" + handlerName)
	if err != nil {
		return err
	}
	serverSource := strings.ReplaceAll(minionFunctionServerTemplate, "__ENTRY__", string(entryLiteral))
	// Write the generated Node 24 HTTP server entrypoint.
	if err := os.WriteFile(filepath.Join(dir, "server.mjs"), []byte(serverSource), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(minionFunctionDockerfile), 0o600)
}

// copyRegularFile copies one local file into a generated temporary function build context.
func copyRegularFile(src, dst string) error {
	data, err := os.ReadFile(src)
	// Fail immediately when the source file cannot be read.
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o600)
}

// validateFunctionSourceLocal checks source.function entry paths offline without building.
func (s *session) validateFunctionSourceLocal(fn model.FunctionSource) error {
	// Validate runtime, entry syntax and architecture first.
	if err := config.ValidateFunctionSource(fn); err != nil {
		return err
	}
	rt := strings.ToLower(strings.TrimSpace(fn.Runtime))
	root := filepath.Dir(s.projectPath())
	// Container runtime accepts an existing local Dockerfile directory or an image reference.
	if rt == "container" {
		candidate := fn.Entry
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(root, candidate)
		}
		if info, statErr := os.Stat(candidate); statErr == nil && info.IsDir() {
			if df, dfErr := os.Stat(filepath.Join(candidate, "Dockerfile")); dfErr != nil || !df.Mode().IsRegular() {
				return model.Err("FUNCTION_SOURCE", "Container function build context requires a Dockerfile")
			}
			return nil
		}
		if strings.ContainsAny(fn.Entry, " \t\r\n") {
			return model.Err("FUNCTION_SOURCE", "Invalid container function image reference")
		}
		return nil
	}
	resolved, err := resolveConfinedEntry(root, fn.Entry)
	if err != nil {
		return err
	}
	if rt == "minion" {
		if info, statErr := os.Stat(resolved); statErr != nil || !info.Mode().IsRegular() {
			return model.Err("FUNCTION_SOURCE", "Minion function entry must be a regular file")
		}
	}
	return nil
}

// resolveConfinedEntry verifies entry exists inside projectRoot and does not escape via symlinks.
func resolveConfinedEntry(projectRoot, entry string) (string, error) {
	absRoot, err := filepath.EvalSymlinks(projectRoot)
	// Broken project roots cannot authorize relative builds.
	if err != nil {
		return "", model.Err("FUNCTION_SOURCE", "Cannot resolve project directory")
	}
	candidate := filepath.Join(absRoot, filepath.FromSlash(entry))
	resolved, err := filepath.EvalSymlinks(candidate)
	// Missing or dangling entries fail before invoking build toolchains.
	if err != nil {
		return "", model.Err("FUNCTION_SOURCE", "Function entry path does not exist: "+entry)
	}
	rel, err := filepath.Rel(absRoot, resolved)
	// Confine all function source paths strictly within the project root.
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", model.Err("FUNCTION_SOURCE", "Function entry must stay inside the project directory")
	}
	return resolved, nil
}
