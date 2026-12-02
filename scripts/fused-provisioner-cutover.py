#!/usr/bin/env python3
"""Preserve tenant identity and resume existing Fused Registry deployments after cutover."""

import base64
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

OWNER = "app.kubernetes.io/managed-by"
DEPLOYMENT = "fused.dev/deployment-id"
KIND = "fused.dev/runtime-kind"
OWNER_VALUE = "fused-provisioner"
REQUIRED = {
    "engine": ("FUSED_DATABASE_URL", "FUSED_LICENSE_KEY", "FUSED_ENCRYPTION_KEY"),
    "threadify": (
        "POSTGRES_URL", "THREADIFY_LICENSE_KEY", "THREADIFY_INSTALLATION_ID",
        "HASH_CHAIN_SECRET_V1",
    ),
}
SUFFIX = {"engine": ".run.usefused.com", "threadify": ".run.threadify.dev"}
KUBECTL = (
    "/usr/local/bin/k3s", "kubectl", "--kubeconfig=/etc/rancher/k3s/k3s.yaml",
    "--context=default", "--request-timeout=15s",
)
SNAPSHOT = "fused-tenants.json"
TARGET = "fused-target.json"
MAX_DOCUMENT = 16 * 1024 * 1024


class CutoverError(Exception):
    """Reports a sanitized failure without Kubernetes output or credentials."""


class NoRedirect(urllib.request.HTTPRedirectHandler):
    """Keep the Registry authorization header on the configured HTTPS origin."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def trusted_file(path, private=True):
    """Accept only explicitly selected files protected against non-root edits."""
    if not path.is_absolute() or path.resolve(strict=True) != path:
        raise CutoverError("Use absolute, canonical site file paths.")
    for parent in path.parents:
        info = parent.stat()
        if info.st_uid != 0 or info.st_mode & 0o022:
            raise CutoverError("Site file ancestors must be root-owned and protected.")
    info = path.stat()
    mask = 0o077 if private else 0o022
    if info.st_uid != 0 or not stat.S_ISREG(info.st_mode) or info.st_mode & mask:
        raise CutoverError("Site files must be root-owned with protected permissions.")
    return path


def private_bytes(path, limit=MAX_DOCUMENT):
    """Read protected data without printing parser inputs."""
    with trusted_file(path).open("rb") as source:
        raw = source.read(limit + 1)
    if len(raw) > limit:
        raise CutoverError("Private site file exceeds its size limit.")
    return raw


def save_snapshot(path, data):
    """Publish one durable snapshot, with exclusive creation and private mode."""
    with tempfile.NamedTemporaryFile(dir=path.parent) as temporary:
        temporary.write(json.dumps(data, sort_keys=True).encode())
        temporary.flush()
        os.fsync(temporary.fileno())
        os.link(temporary.name, path)
    sync_directory(path.parent)


def sync_directory(path):
    """Persist the directory entry before an old cluster can be shut down."""
    directory = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(directory)
    finally:
        os.close(directory)


def kube(*args, value=None):
    """Use the local cluster with bounded requests and suppress Secret diagnostics."""
    result = subprocess.run(
        [*KUBECTL, *args], input=None if value is None else json.dumps(value).encode(),
        stdout=subprocess.PIPE if value is None else subprocess.DEVNULL,
        stderr=subprocess.DEVNULL, timeout=30,
    )
    if result.returncode != 0 or len(result.stdout or b"") > MAX_DOCUMENT:
        raise CutoverError(f"Kubernetes {args[0]} failed. Inspect the cluster locally.")
    return json.loads(result.stdout) if result.stdout and result.stdout.strip() else None


def cluster_identity():
    """Bind the snapshot to the original Kubernetes cluster."""
    return kube("get", "namespace", "kube-system", "-o", "json")["metadata"]["uid"]


def registry_origin(value):
    """Accept a pinned HTTPS origin without embedded credentials or redirects."""
    parsed = urllib.parse.urlsplit(value)
    if (parsed.scheme != "https" or not parsed.hostname or parsed.username is not None
            or parsed.path not in ("", "/") or parsed.query or parsed.fragment):
        raise CutoverError("Set registryURL to the Registry HTTPS origin.")
    return value.rstrip("/")


def registry_request(origin, token, tenant, action=None, operation=None):
    """Read or transition an existing product-scoped Registry deployment."""
    path = f'/admin/{tenant["kind"]}-deployments/{tenant["id"]}'
    headers = {"Authorization": "Bearer " + token}
    if action:
        path += "/" + action
        headers["Idempotency-Key"] = operation
    request = urllib.request.Request(
        origin + path, headers=headers, data=b"" if action else None,
        method="POST" if action else "GET",
    )
    try:
        with urllib.request.build_opener(NoRedirect).open(request, timeout=15) as response:
            raw = response.read(MAX_DOCUMENT + 1)
    except (urllib.error.URLError, TimeoutError):
        raise CutoverError(f'Registry request failed for {tenant["id"]}.') from None
    if len(raw) > MAX_DOCUMENT:
        raise CutoverError("Registry status exceeded its size limit.")
    body = json.loads(raw)
    if body.get("deployment_id") != tenant["id"]:
        raise CutoverError("Registry returned a different deployment identity.")
    return body


def endpoint_host(url, kind):
    """Restrict public checks to the instance's configured domain family."""
    parsed = urllib.parse.urlsplit(url)
    if (parsed.scheme != "https" or not parsed.hostname or parsed.username is not None
            or parsed.path not in ("", "/") or parsed.port not in (None, 443)
            or parsed.query or parsed.fragment or not parsed.hostname.endswith(SUFFIX[kind])):
        raise CutoverError("Tenant HTTPS hostname does not match the supported domain family.")
    return parsed.hostname


def compatible_secret(secret, kind, namespace, identity):
    """Require each product's exact write-only credential and installation keys."""
    meta = secret["metadata"]
    if (meta.get("name") != f"{kind}-runtime" or meta.get("namespace") != namespace
            or meta.get("labels", {}).get(DEPLOYMENT) != identity):
        raise CutoverError(f"Runtime Secret ownership mismatch in {namespace}.")
    for key in REQUIRED[kind]:
        if not base64.b64decode(secret.get("data", {}).get(key, ""), validate=True):
            raise CutoverError(f"Required runtime Secret key {key} is missing in {namespace}.")


def namespace_spec(namespace):
    """Discard server-assigned metadata while preserving the provisioner's ownership labels."""
    meta = namespace["metadata"]
    return {
        "apiVersion": "v1", "kind": "Namespace",
        "metadata": {"name": meta["name"], "labels": meta["labels"]},
    }


def capture_tenant(namespace, origin, token, retained=False):
    """Capture one retained Secret, PVC reference and public routing identity."""
    meta = namespace["metadata"]
    name = meta["name"]
    identity = meta["labels"][DEPLOYMENT]
    kind = meta["labels"].get(KIND, "engine")
    tenant = {"id": identity, "kind": kind, "namespace": namespace_spec(namespace)}
    suffix = hashlib.sha256(identity.encode()).hexdigest()[:12]
    if kind not in REQUIRED or name != f"fused-dep-{suffix}":
        raise CutoverError(f"Unexpected provisioner namespace or runtime kind for {identity}.")
    observed = registry_request(origin, token, tenant)
    state = "retained" if retained else "ready"
    if observed.get("status") != state:
        raise CutoverError(f"Registry deployment {identity} must be {state} before cutover.")
    if retained:
        tenant["retained"] = True
        verify_no_workload(tenant)
    if observed.get("namespace") not in (None, "", name) or observed.get("runtime_kind") not in (None, "", kind):
        raise CutoverError(f"Registry placement differs from the source namespace for {identity}.")
    endpoint = observed.get("http_endpoint") or ""
    if not retained or endpoint:
        endpoint_host(endpoint, kind)
    tenant["https"] = endpoint
    tenant["grpc"] = observed.get("grpc_endpoint", "")
    tenant["image"] = observed.get("runtime_image") or observed.get("engine_image")
    tenant["generation"] = observed.get("desired_generation")
    if not tenant["image"] or not isinstance(tenant["generation"], int) or tenant["generation"] < 1:
        raise CutoverError(f"Registry has no recorded image or desired generation for {identity}.")
    secret = kube("get", "secret", f"{kind}-runtime", "-n", name, "-o", "json")
    compatible_secret(secret, kind, name, identity)
    tenant["secret"] = {
        "apiVersion": "v1", "kind": "Secret", "type": secret["type"],
        "metadata": {"name": f"{kind}-runtime", "namespace": name, "labels": secret["metadata"]["labels"]},
        "data": secret["data"],
    }
    tenant["pvc"] = f"{kind}-data"
    claim = tenant_claim(tenant)
    volume = kube("get", "pv", claim["spec"]["volumeName"], "-o", "json")
    claim_ref = volume["spec"].get("claimRef", {})
    if claim_ref.get("uid") != claim["metadata"]["uid"]:
        raise CutoverError(f"Source volume binding changed for {identity}.")
    tenant["volume"] = {
        "name": volume["metadata"]["name"], "spec": volume["spec"],
        "request": claim["spec"]["resources"]["requests"]["storage"],
    }
    return tenant


def source_namespaces(ids):
    """Require an exact allowlist of all provisioner-managed tenant namespaces."""
    inventory = kube("get", "namespaces", "-l", f"{OWNER}={OWNER_VALUE}", "-o", "json")
    namespaces = {}
    for ns in inventory["items"]:
        identity = ns["metadata"]["labels"][DEPLOYMENT]
        if identity in namespaces:
            raise CutoverError("Multiple Kubernetes namespaces share a deployment ID.")
        namespaces[identity] = ns
    if set(namespaces) != set(ids):
        raise CutoverError("Reviewed deploymentIDs must match the managed tenant namespace inventory.")
    return namespaces


def capture(ids, origin, token, retained=()):
    """Preserve the approved tenant inputs in stable selection order."""
    namespaces = source_namespaces(ids)
    return [capture_tenant(namespaces[identity], origin, token, identity in retained) for identity in ids]


def verify_no_workload(tenant):
    """Require retained tenants to have neither compute nor tenant ingress."""
    namespace = tenant["namespace"]["metadata"]["name"]
    resources = kube("get", "deployments,pods,ingresses", "-n", namespace, "-o", "json")["items"]
    if resources:
        raise CutoverError(f'Retained Registry deployment {tenant["id"]} still has compute or ingress.')


def tenant_claim(tenant):
    """Require a bound PVC owned by the original provisioner deployment."""
    name = tenant["namespace"]["metadata"]["name"]
    claim = kube("get", "pvc", tenant["pvc"], "-n", name, "-o", "json")
    if (claim["metadata"].get("labels", {}).get(DEPLOYMENT) != tenant["id"]
            or claim["status"].get("phase") != "Bound" or not claim["spec"].get("volumeName")):
        raise CutoverError(f'Expected bound PVC {tenant["pvc"]} in {name}.')
    return claim


def seed(tenant):
    """Create the original namespace and Secret, preserving any compatible replay."""
    namespace = tenant["namespace"]
    name = namespace["metadata"]["name"]
    existing = kube("get", "namespace", name, "--ignore-not-found", "-o", "json")
    if existing is None:
        kube("create", "-f", "-", value=namespace)
    else:
        labels = existing["metadata"].get("labels", {})
        keys = (OWNER, DEPLOYMENT, KIND, "fused.dev/workspace-id", "pod-security.kubernetes.io/enforce")
        if any(labels.get(key) != namespace["metadata"]["labels"].get(key) for key in keys):
            raise CutoverError(f"Refusing to adopt a different namespace named {name}.")
    kind = tenant["kind"]
    secret = kube("get", "secret", f"{kind}-runtime", "-n", name, "--ignore-not-found", "-o", "json")
    if secret is None:
        kube("create", "-f", "-", value=tenant["secret"])
        return
    check_secret_matches(tenant, secret)


def check_secret_matches(tenant, secret):
    """Compare credential identity without logging or replacing values."""
    name = tenant["namespace"]["metadata"]["name"]
    kind = tenant["kind"]
    compatible_secret(secret, kind, name, tenant["id"])
    source = tenant["secret"]["data"]
    if secret.get("type") != tenant["secret"]["type"] or any(
        secret["data"][key] != source[key] for key in REQUIRED[kind]
    ):
        raise CutoverError(f"Refusing to replace a different runtime Secret in {name}.")


def transition(tenant, origin, token, snapshot_id, action):
    """Resume interrupted requests with a stable per-snapshot idempotency key."""
    initial, busy, final = {
        "suspend": ("ready", "suspending", "suspended"),
        "resume": ("suspended", "resuming", "ready"),
    }[action]
    operation = str(uuid.uuid5(uuid.UUID(snapshot_id), tenant["id"] + ":" + action))
    state = checked_status(tenant, registry_request(origin, token, tenant))
    if state == initial:
        state = checked_status(tenant, registry_request(origin, token, tenant, action, operation))
    deadline = time.monotonic() + 300
    while state == busy and time.monotonic() < deadline:
        time.sleep(2)
        state = checked_status(tenant, registry_request(origin, token, tenant))
    if state != final:
        raise CutoverError(f'Registry {action} did not reach {final} for {tenant["id"]}.')


def checked_status(tenant, observed):
    """Block on drift in Registry's immutable cutover inputs."""
    image = observed.get("runtime_image") or observed.get("engine_image")
    if image != tenant["image"] or observed.get("desired_generation") != tenant["generation"]:
        raise CutoverError(f'Registry deployment changed after snapshot for {tenant["id"]}.')
    return observed["status"]


def verify_https(tenant, origin, token):
    """Verify the original Registry hostname and certificate-valid health endpoint."""
    observed = registry_request(origin, token, tenant)
    if (checked_status(tenant, observed) != "ready" or observed.get("http_endpoint") != tenant["https"]
            or observed.get("grpc_endpoint", "") != tenant["grpc"]):
        raise CutoverError(f'Restored Registry endpoints differ for {tenant["id"]}.')
    host = endpoint_host(tenant["https"], tenant["kind"])
    try:
        with urllib.request.build_opener(NoRedirect).open(f"https://{host}/health", timeout=15) as response:
            if response.status != 200:
                raise CutoverError(f"Tenant HTTPS health failed for {host}.")
    except (urllib.error.URLError, TimeoutError):
        raise CutoverError(f"Tenant HTTPS health failed for {host}.") from None


def host_stage(hook, stage, work):
    """Run the site's ingress, PVC and data-verification procedure."""
    if subprocess.run([str(hook), stage, str(work)]).returncode != 0:
        raise CutoverError(f"Site host hook failed at {stage}.")


def load_site(work):
    """Keep the Registry admin token in process memory and off the command line."""
    config = json.loads(private_bytes(work / "fused-site.json"))
    ids = config["deploymentIDs"]
    if (not isinstance(ids, list) or not ids or len(ids) > 32
            or not all(isinstance(item, str) and re.fullmatch(r"[A-Za-z0-9_-]{1,128}", item) for item in ids)
            or len(ids) != len(set(ids))):
        raise CutoverError("List the unique, reviewed Registry deployment IDs in fused-site.json.")
    retained = config.get("retainedDeploymentIDs", [])
    if (not isinstance(retained, list) or any(not isinstance(item, str) or item not in ids for item in retained)
            or len(set(retained)) != len(retained)):
        raise CutoverError("List retained deployments as a unique subset of deploymentIDs.")
    origin = registry_origin(config["registryURL"])
    token = private_bytes(Path(config["registryTokenFile"]), 16384).decode().strip()
    if not token or any(char.isspace() for char in token):
        raise CutoverError("Registry admin token file is empty or invalid.")
    hook = trusted_file(Path(config["hostHook"]), private=False)
    if not os.access(hook, os.X_OK):
        raise CutoverError("hostHook must be executable.")
    return ids, origin, token, hook, set(retained)


def restore_target(work, hook, target, tenants):
    """Record populated PVCs before starting any tenant writer in the replacement cluster."""
    marker = work / TARGET
    configured = marker.exists()
    if configured and json.loads(private_bytes(marker))["cluster"] != target:
        raise CutoverError("The prepared Fused restore target is a different cluster.")
    for tenant in tenants:
        seed(tenant)
    if not configured:
        host_stage(hook, "target", work)
    for tenant in tenants:
        claim = tenant_claim(tenant)
        if claim["spec"]["resources"]["requests"]["storage"] != tenant["volume"]["request"]:
            raise CutoverError(f'Restored PVC capacity differs for {tenant["id"]}.')
    if not configured:
        save_snapshot(marker, {"cluster": target})


def run(stage, work):
    """Implement the server runner's site protocol with existing Registry identities."""
    ids, origin, token, hook, retained = load_site(work)
    path = work / SNAPSHOT
    if stage in ("check", "snapshot"):
        source = cluster_identity()
        tenants = capture(ids, origin, token, retained)
        if stage == "snapshot":
            if path.exists():
                prior = json.loads(private_bytes(path))
                if prior["cluster"] != source or prior["tenants"] != tenants:
                    raise CutoverError("Source changed after the saved Fused tenant snapshot.")
            else:
                save_snapshot(path, {"id": str(uuid.uuid4()), "cluster": source, "tenants": tenants})
        host_stage(hook, stage, work)
        return
    saved = json.loads(private_bytes(path))
    tenants = saved["tenants"]
    if ([tenant["id"] for tenant in tenants] != ids
            or {tenant["id"] for tenant in tenants if tenant.get("retained")} != retained):
        raise CutoverError("Site deployment selection differs from the saved snapshot.")
    active = [tenant for tenant in tenants if not tenant.get("retained")]
    retained_tenants = [tenant for tenant in tenants if tenant.get("retained")]
    if stage == "quiesce":
        marker = work / "fused-tenants-suspended"
        if not marker.exists():
            if cluster_identity() != saved["cluster"]:
                raise CutoverError("Refusing to suspend tenants on a different source cluster.")
            source_namespaces(ids)
            for tenant in tenants:
                name = tenant["namespace"]["metadata"]["name"]
                secret = kube("get", "secret", f'{tenant["kind"]}-runtime', "-n", name, "-o", "json")
                check_secret_matches(tenant, secret)
            for tenant in retained_tenants:
                verify_retained(tenant, origin, token)
            for tenant in active:
                transition(tenant, origin, token, saved["id"], "suspend")
            marker.mkdir()
            sync_directory(work)
        host_stage(hook, stage, work)
        return
    target = cluster_identity()
    if target == saved["cluster"]:
        raise CutoverError("Refusing to restore onto the old Kubernetes cluster.")
    if not (work / "fused-tenants-suspended").is_dir():
        raise CutoverError("Fused tenant suspension was not verified for this cutover.")
    if stage == "restore":
        if not (work / TARGET).exists():
            for tenant in tenants:
                expected = "retained" if tenant.get("retained") else "suspended"
                if checked_status(tenant, registry_request(origin, token, tenant)) != expected:
                    raise CutoverError(f'Registry deployment {tenant["id"]} must be {expected} before restoring PVCs.')
        restore_target(work, hook, target, tenants)
        for tenant in retained_tenants:
            verify_retained(tenant, origin, token)
        for tenant in active:
            transition(tenant, origin, token, saved["id"], "resume")
        return
    if stage == "verify":
        if json.loads(private_bytes(work / TARGET))["cluster"] != target:
            raise CutoverError("The prepared Fused restore target is a different cluster.")
        for tenant in retained_tenants:
            verify_retained(tenant, origin, token)
            name = tenant["namespace"]["metadata"]["name"]
            secret = kube("get", "secret", f'{tenant["kind"]}-runtime', "-n", name, "-o", "json")
            check_secret_matches(tenant, secret)
            tenant_claim(tenant)
        for tenant in active:
            verify_https(tenant, origin, token)
        host_stage(hook, stage, work)
        return
    raise CutoverError("Unknown site stage.")


def verify_retained(tenant, origin, token):
    """Recheck the retained state without submitting a Registry action."""
    if checked_status(tenant, registry_request(origin, token, tenant)) != "retained":
        raise CutoverError(f'Registry deployment {tenant["id"]} is no longer retained.')
    verify_no_workload(tenant)


def main():
    """Run as a root-owned cutover hook, without printing raw failure details."""
    if os.geteuid() != 0 or len(sys.argv) != 3 or sys.argv[1] not in (
        "check", "snapshot", "quiesce", "restore", "verify",
    ):
        raise CutoverError("Run as root with a site stage and private backup directory.")
    work = Path(sys.argv[2])
    info = work.stat()
    if (not work.is_absolute() or work.resolve(strict=True) != work or info.st_uid != 0
            or not stat.S_ISDIR(info.st_mode) or info.st_mode & 0o077):
        raise CutoverError("Set a canonical root-owned private backup directory.")
    os.umask(0o077)
    run(sys.argv[1], work)


if __name__ == "__main__":
    try:
        main()
    except CutoverError as error:
        sys.exit(f"Fused cutover: {error}")
    except (OSError, ValueError, KeyError, TypeError, AttributeError, subprocess.TimeoutExpired):
        sys.exit("Fused cutover: invalid site data or local operation failed. Inspect the protected inputs.")
