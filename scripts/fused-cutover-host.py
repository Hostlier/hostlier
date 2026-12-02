#!/usr/bin/env python3
"""Restore the reviewed single-node Fused site on Hostlier's replacement K3s."""

import base64
import copy
import hashlib
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import stat
import subprocess
import sys
import tempfile
import time

shared = runpy.run_path(str(Path(__file__).resolve().with_name("fused-provisioner-cutover.py")))
CutoverError = shared["CutoverError"]
kube = shared["kube"]
private_bytes = shared["private_bytes"]
save_snapshot = shared["save_snapshot"]
cluster_identity = shared["cluster_identity"]
K3S = Path("/var/lib/rancher/k3s")
STORAGE = K3S / "storage"
TARGET_SECCOMP = Path("/var/lib/kubelet/seccomp")
SOURCE_SECCOMP = (K3S / "agent/kubelet/seccomp", TARGET_SECCOMP)
APPARMOR_PROFILES = Path("/sys/kernel/security/apparmor/profiles")
NATIVE_JOURNAL = Path("/var/lib/hostlier/migration.json")
PROVISIONER = "fused-provisioner"
PROVISIONER_NS = "fused-system"
PROVISIONER_DEP = (PROVISIONER_NS, "fused-provisioner-fused-provisioner")
PROVISIONER_CHART = Path("/var/www/ensync_dev/provisioner/deploy/helm/fused-provisioner")
BRIDGE_IMAGE = "ghcr.io/usefused/fused-bridge-registry@sha256:"
SYSTEM_DEPLOYMENTS = {("kube-system", n) for n in ("coredns", "local-path-provisioner", "metrics-server", "traefik")}
HELM = ("/usr/local/bin/helm", "--kubeconfig", "/etc/rancher/k3s/k3s.yaml", "--kube-context", "default")
RSYNC = ("/usr/bin/rsync", "-aHAX", "--numeric-ids", "--sparse")
BACKUP = "fused-host.json"
ANNOTATION = "hostlier.io/fused-cutover"
SYSTEMCTL = "/usr/bin/systemctl"
SYNC = "/usr/bin/sync"
UNIT = "k3s.service"
LABEL = "kubernetes.io/hostname"
VOLUME_DIRECTORY = re.compile(r"[a-z0-9][a-z0-9._-]{0,254}")
ARTIFACT = re.compile(r"[a-zA-Z0-9.+-]+\.tgz")
INPUT_KINDS = {
    "configmaps": ("v1", "ConfigMap"), "secrets": ("v1", "Secret"),
    "serviceaccounts": ("v1", "ServiceAccount"),
    "networkpolicies": ("networking.k8s.io/v1", "NetworkPolicy"),
}


def command(args, input_data=None, timeout=45, ok=(0,)):
    """Keep credential-bearing Helm and Kubernetes diagnostics off the terminal."""
    result = subprocess.run(
        args, input=input_data, stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL, timeout=timeout,
    )
    if result.returncode not in ok:
        raise CutoverError(f"{Path(args[0]).name} {args[1]} failed (exit {result.returncode}).")
    return result.stdout


def helm(*args, input_data=None, timeout=45):
    """Use the explicitly configured local cluster for all Helm commands."""
    return command((*HELM, *args), input_data, timeout)


def read_json(path):
    """Load a root-only cutover record."""
    return json.loads(private_bytes(path))


def identity(obj):
    """Return the stable namespaced identity of a Kubernetes object."""
    meta = obj["metadata"]
    return meta.get("namespace", ""), meta["name"]


def lookup(kind, name, namespace=""):
    """Return an object or positive evidence that it is absent."""
    flags = ("-n", namespace) if namespace else ()
    return kube("get", kind, name, *flags, "--ignore-not-found", "-o", "json")


def clean(obj):
    """Copy desired configuration without source UIDs or server-generated metadata."""
    result = copy.deepcopy(obj)
    meta = result["metadata"]
    result["metadata"] = {k: meta[k] for k in ("name", "namespace", "labels", "annotations") if k in meta}
    notes = result["metadata"].get("annotations", {})
    for key in ("kubectl.kubernetes.io/last-applied-configuration", "deployment.kubernetes.io/revision"):
        notes.pop(key, None)
    result.pop("status", None)
    return result


def tenant_names(config):
    """Derive the exact tenant namespaces from the provisioner's deployment IDs."""
    ids = config["deploymentIDs"]
    return {"fused-dep-" + hashlib.sha256(item.encode()).hexdigest()[:12] for item in ids}


def node_name():
    """Require one ready node and a stable hostname for local volume affinity."""
    nodes = kube("get", "nodes", "-o", "json")["items"]
    if len(nodes) != 1:
        raise CutoverError("This site hook requires one K3s node.")
    node = nodes[0]
    if not any(c["type"] == "Ready" and c["status"] == "True" for c in node["status"]["conditions"]):
        raise CutoverError("The K3s node is not ready.")
    return node["metadata"]["labels"][LABEL]


def image_set(deployment):
    """Identify all images rendered into one deployment."""
    pod = deployment["spec"]["template"]["spec"]
    return {item["image"] for key in ("containers", "initContainers") for item in pod.get(key, [])}


def inventory(tenants, bridge=None):
    """Reject controllers beyond the reviewed tenants, add-ons, and Bridge Registry."""
    deployments = kube("get", "deployments", "-A", "-o", "json")["items"]
    candidates = [d for d in deployments if len(image_set(d)) == 1
                  and any(re.fullmatch(re.escape(BRIDGE_IMAGE) + r"[a-f0-9]{64}", image) for image in image_set(d))]
    if len(candidates) != 1:
        raise CutoverError("Expected one pinned Fused Bridge Registry deployment.")
    bridge_deployment = candidates[0]
    namespace, name = identity(bridge_deployment)
    if (not re.fullmatch(r"hosting-[a-f0-9-]{36}", namespace) or name != "app"
            or bridge is not None and bridge != namespace):
        raise CutoverError("Bridge Registry is in an unexpected namespace.")
    allowed = SYSTEM_DEPLOYMENTS | {PROVISIONER_DEP, (namespace, name)}
    for deployment in deployments:
        ns, name = identity(deployment)
        if (ns, name) not in allowed and (ns not in tenants or name not in ("engine", "threadify")):
            raise CutoverError(f"Unreviewed Kubernetes deployment {ns}/{name}.")
    if not (SYSTEM_DEPLOYMENTS | {PROVISIONER_DEP}).issubset({identity(d) for d in deployments}):
        raise CutoverError("A required K3s add-on or provisioner deployment is missing.")
    reviewed = {identity(d) for d in deployments}
    replica_sets = {
        identity(rs) for rs in kube("get", "replicasets", "-A", "-o", "json")["items"]
        if any(owner.get("controller") and owner["kind"] == "Deployment"
               and (identity(rs)[0], owner["name"]) in reviewed
               for owner in rs["metadata"].get("ownerReferences", []))
    }
    for pod in kube("get", "pods", "-A", "-o", "json")["items"]:
        ns, name = identity(pod)
        if pod["status"].get("phase") not in ("Succeeded", "Failed") and not any(
            owner.get("controller") and owner["kind"] == "ReplicaSet" and (ns, owner["name"]) in replica_sets
            for owner in pod["metadata"].get("ownerReferences", [])
        ):
            raise CutoverError(f"Unreviewed live Kubernetes pod {ns}/{name}.")
    for kind in ("statefulsets", "daemonsets", "cronjobs", "jobs"):
        for item in kube("get", kind, "-A", "-o", "json")["items"]:
            complete = kind == "jobs" and any(
                c["type"] in ("Complete", "Failed") and c["status"] == "True"
                for c in item.get("status", {}).get("conditions", [])
            )
            if not complete:
                raise CutoverError(f"Unreviewed Kubernetes {kind} {identity(item)}.")
    return bridge_deployment, deployments


def namespace_inputs(namespace, kinds):
    """Capture only input objects from the two explicitly restored namespaces."""
    inputs = [clean(kube("get", "namespace", namespace, "-o", "json"))]
    for kind in kinds:
        for item in kube("get", kind, "-n", namespace, "-o", "json")["items"]:
            if kind == "configmaps" and identity(item)[1] == "kube-root-ca.crt":
                continue
            if item.get("type") in ("kubernetes.io/service-account-token", "helm.sh/release.v1"):
                continue
            if kind == "serviceaccounts" and item["metadata"]["name"] == "default":
                if item.get("imagePullSecrets"):
                    raise CutoverError("Default Bridge service account has custom image pull credentials.")
                continue
            if item["metadata"].get("annotations", {}).get("meta.helm.sh/release-name"):
                if namespace == PROVISIONER_NS:
                    continue
                raise CutoverError("Bridge Registry has Helm-owned inputs requiring separate recovery.")
            restored = clean(item)
            restored["apiVersion"], restored["kind"] = INPUT_KINDS[kind]
            if kind == "serviceaccounts":
                restored.pop("secrets", None)
            inputs.append(restored)
    return inputs


def bridge_inputs(bridge):
    """Preserve the dedicated Bridge Registry deployment and ClusterIP."""
    ns, service_name = identity(bridge)
    service = kube("get", "service", service_name, "-n", ns, "-o", "json")
    if (service["spec"].get("type") != "ClusterIP" or not service["spec"].get("clusterIP")
            or len(kube("get", "services", "-n", ns, "-o", "json")["items"]) != 1
            or kube("get", "pvc,ingress", "-n", ns, "-o", "json")["items"]):
        raise CutoverError("Bridge Registry routing or storage differs from the reviewed layout.")
    pod = bridge["spec"]["template"]["spec"]
    if any("persistentVolumeClaim" in v or "hostPath" in v for v in pod.get("volumes", [])):
        raise CutoverError("Bridge Registry has an unreviewed persistent mount.")
    bridge = clean(bridge)
    bridge.update(apiVersion="apps/v1", kind="Deployment")
    return namespace_inputs(ns, ("configmaps", "secrets", "serviceaccounts", "networkpolicies")) + [
        clean(service), bridge,
    ]


def release_values(release, namespace):
    """Keep the running release's values without logging them."""
    return json.loads(helm("get", "values", release, "-n", namespace, "-o", "json")) or {}


def releases():
    """Select the installed chart versions and the exact local chart inputs."""
    installed = {row["name"]: row for row in json.loads(helm("list", "-A", "-o", "json"))}
    result = []
    for old, name, ns in (
        ("traefik-crd", "fused-site-traefik-crd", "kube-system"),
        ("traefik", "fused-site-traefik", "kube-system"),
        (PROVISIONER, PROVISIONER, PROVISIONER_NS),
    ):
        row = installed[old]
        chart = row["chart"] + ".tgz"
        if row["namespace"] != ns or row["status"] != "deployed" or not ARTIFACT.fullmatch(chart):
            raise CutoverError(f"Unexpected Helm release {old}.")
        path = PROVISIONER_CHART if old == PROVISIONER else K3S / "server/static/charts" / chart
        values = release_values(old, ns)
        if old == "traefik":
            # Keep the IngressClass and backing Service names while separating Helm ownership from packaged K3s.
            values["fullnameOverride"] = "traefik"
            values.setdefault("ingressClass", {})["name"] = "traefik"
        result.append({"old": old, "name": name, "namespace": ns,
                       "chart": chart, "source": str(path), "values": values})
    return result


def review_chart(item, live):
    """Verify the local chart renders the live image and existing ingress ports."""
    rendered = helm("template", item["name"], item["source"], "-n", item["namespace"], "-f", "-",
                    input_data=json.dumps(item["values"]).encode()).decode()
    images = set(re.findall(r"(?m)^\s+image:\s+[\"']?([^\s\"']+)", rendered))
    if live is not None and images != image_set(live):
        raise CutoverError(f"Local {item['old']} chart does not render the running image.")
    if item["old"] == "traefik":
        ingress = re.search(r"""(?m)^kind: IngressClass\s*\nmetadata:\s*\n(?: +[^\n]*\n)*? +name: ["']?traefik["']?\s*$""", rendered)
        ports = {int(port) for port in re.findall(r"nodePort:\s+(\d+)", rendered)}
        if not ingress or ports != {30080, 30443}:
            raise CutoverError("Traefik chart does not render the original IngressClass and NodePorts.")


def local_leaf(spec):
    """Accept the verified local-path layout under the source K3s storage root."""
    source = spec.get("local", {}).get("path", "")
    path = Path(source)
    if (str(path) != source or path.parent != STORAGE or not VOLUME_DIRECTORY.fullmatch(path.name)
            or spec.get("storageClassName") != "local-path"
            or spec.get("accessModes") != ["ReadWriteOnce"]
            or spec.get("volumeMode", "Filesystem") != "Filesystem"):
        raise CutoverError("Tenant PV is outside the supported local-path storage layout.")
    return path.name


def local_volume_specs(tenants, node):
    """Require a real, bound, node-affine volume per reviewed namespace before stopping K3s."""
    volumes = kube("get", "pv", "-o", "json")["items"]
    if len(volumes) != len(tenants):
        raise CutoverError("Unreviewed persistent volume in the source cluster.")
    seen = set()
    for volume in volumes:
        spec = volume["spec"]
        ns = spec["claimRef"]["namespace"]
        if ns not in tenants or ns in seen:
            raise CutoverError("The source PV inventory differs from the tenant inventory.")
        seen.add(ns)
        leaf = local_leaf(spec)
        if not (STORAGE / leaf).is_dir() or (STORAGE / leaf).resolve() != STORAGE / leaf:
            raise CutoverError("Source tenant volume directory is missing or redirected.")
        need_node_affinity(spec, node)


def need_node_affinity(spec, node):
    """Bind retained local data only to the reviewed node."""
    terms = spec["nodeAffinity"]["required"]["nodeSelectorTerms"]
    for term in terms:
        expressions = term.get("matchExpressions", [])
        if expressions == [{"key": LABEL, "operator": "In", "values": [node]}] and not term.get("matchFields"):
            continue
        raise CutoverError("Tenant PV node affinity differs from the reviewed local node.")
    if not terms:
        raise CutoverError("Tenant PV has no local node affinity.")


def profile_path(value):
    """Resolve only relative kubelet seccomp profile names."""
    path = Path(value)
    if path.is_absolute() or path.as_posix() != value or any(
        not re.fullmatch(r"[a-zA-Z0-9_.-]+", part) or part in (".", "..") for part in path.parts
    ) or path.suffix != ".json":
        raise CutoverError("A workload references an invalid localhost seccomp profile.")
    return path


def verify_apparmor(profiles):
    """Confirm system-wide AppArmor profiles are loaded in enforce mode."""
    if profiles:
        lines = set(APPARMOR_PROFILES.read_text().splitlines())
        if any(f"{name} (enforce)" not in lines for name in profiles):
            raise CutoverError("A required AppArmor profile is not loaded in enforce mode.")


def capture_profiles(workloads):
    """Record node-local profiles referenced by the reviewed workload templates."""
    files, apparmor = set(), set()
    for deployment in workloads:
        template = deployment["spec"]["template"]
        pod = template["spec"]
        containers = pod.get("containers", []) + pod.get("initContainers", [])
        for item in [pod, *containers]:
            for field, target in (("seccompProfile", files), ("appArmorProfile", apparmor)):
                profile = item.get("securityContext", {}).get(field, {})
                if profile.get("type") == "Localhost":
                    target.add(profile["localhostProfile"])
        for key, value in template.get("metadata", {}).get("annotations", {}).items():
            if value.startswith("localhost/"):
                if key.startswith("container.apparmor.security.beta.kubernetes.io/"):
                    apparmor.add(value.removeprefix("localhost/"))
                if key == "seccomp.security.alpha.kubernetes.io/pod" or key.startswith(
                    "container.seccomp.security.alpha.kubernetes.io/"
                ):
                    files.add(value.removeprefix("localhost/"))
    verify_apparmor(apparmor)
    profiles = {}
    for value in sorted(files):
        relative = profile_path(value)
        candidates = [root / relative for root in SOURCE_SECCOMP if (root / relative).exists()]
        if not candidates:
            raise CutoverError("A source localhost seccomp profile is missing.")
        values = {shared["trusted_file"](path, private=False).read_bytes() for path in candidates}
        if len(values) != 1:
            raise CutoverError("The source kubelet roots contain different localhost seccomp profiles.")
        data = values.pop()
        json.loads(data)
        profiles[value] = base64.b64encode(data).decode()
    return {"seccomp": profiles, "apparmor": sorted(apparmor)}


def restore_profiles(profiles):
    """Publish required seccomp files before creating workload pods."""
    verify_apparmor(profiles["apparmor"])
    if not profiles["seccomp"]:
        return
    args = command((SYSTEMCTL, "show", UNIT, "-p", "ExecStart", "--value")).decode()
    roots = re.findall(r"--kubelet-arg=root-dir=([^\s;]+)", args)
    if roots not in ([], [str(TARGET_SECCOMP.parent)]):
        raise CutoverError("Replacement kubelet is not using the reviewed profile root.")
    root = TARGET_SECCOMP if roots else SOURCE_SECCOMP[0]
    for name, encoded in profiles["seccomp"].items():
        path = root / profile_path(name)
        if path.resolve() != path:
            raise CutoverError("Replacement seccomp profile path is redirected.")
        path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        for directory in path.parents:
            info = directory.stat()
            if info.st_uid != 0 or info.st_mode & 0o022:
                raise CutoverError("Replacement seccomp profile directory is not protected.")
        data = base64.b64decode(encoded, validate=True)
        if not path.exists():
            with tempfile.NamedTemporaryFile(dir=path.parent) as output:
                output.write(data)
                output.flush()
                os.fsync(output.fileno())
                os.link(output.name, path)
            shared["sync_directory"](path.parent)
        elif shared["trusted_file"](path, private=False).read_bytes() != data:
            raise CutoverError("Refusing to overwrite a different localhost seccomp profile.")


def stage_plan(config):
    """Inspect the live source without creating files or changing cluster state."""
    for binary in (HELM[0], RSYNC[0], SYSTEMCTL, SYNC):
        if not os.access(binary, os.X_OK):
            raise CutoverError(f"Required executable is missing: {binary}.")
    fragment = command((SYSTEMCTL, "show", UNIT, "-p", "FragmentPath", "--value")).decode().strip()
    if fragment != "/etc/systemd/system/k3s.service":
        raise CutoverError("Expected the standard local K3s systemd unit.")
    tenants = tenant_names(config)
    bridge, workloads = inventory(tenants)
    node = node_name()
    local_volume_specs(tenants, node)
    chart_deployments = {
        PROVISIONER: PROVISIONER_DEP, "traefik": ("kube-system", "traefik"),
    }
    deployments = {identity(d): d for d in workloads}
    charts = releases()
    for chart in charts:
        review_chart(chart, deployments.get(chart_deployments.get(chart["old"])))
    return {
        "cluster": cluster_identity(), "node": node, "bridge": identity(bridge)[0],
        "bridgeObjects": bridge_inputs(bridge),
        "provisionerObjects": namespace_inputs(PROVISIONER_NS, ("configmaps", "secrets")),
        "profiles": capture_profiles(workloads),
        "charts": charts, "replicas": [
            {"ns": identity(d)[0], "name": identity(d)[1], "count": d["spec"].get("replicas", 1)}
            for d in workloads if identity(d)[0] not in tenants
        ],
    }


def snapshot_host(work, plan):
    """Stage and checksum local chart packages before publishing the backup receipt."""
    artifacts = work / "fused-host-charts"
    artifacts.mkdir(mode=0o700, exist_ok=True)
    previous = work / BACKUP
    sources = [Path(item["source"]) for item in plan["charts"]]
    plan = copy.deepcopy(plan)
    for item in plan["charts"]:
        item.pop("source")
    if previous.exists():
        saved = read_json(previous)
        for item, source in zip(saved["charts"], sources):
            package = artifacts / item["chart"]
            checksum = item.pop("sha256")
            if digest_file(package) != checksum or source.is_file() and digest_file(source) != checksum:
                raise CutoverError("Saved chart differs from the reviewed chart.")
        if saved != plan:
            raise CutoverError("Source changed after the host snapshot was saved.")
        return
    with tempfile.TemporaryDirectory(dir=work) as staging:
        for item, source in zip(plan["charts"], sources):
            if source.is_dir():
                helm("package", str(source), "--destination", staging)
                source = Path(staging) / item["chart"]
            with tempfile.NamedTemporaryFile(dir=staging, delete=False) as output, source.open("rb") as input_file:
                shutil.copyfileobj(input_file, output)
                output.flush()
                os.fsync(output.fileno())
            package = Path(output.name)
            item["sha256"] = digest_file(package)
            os.replace(package, artifacts / item["chart"])
    shared["sync_directory"](artifacts)
    save_snapshot(previous, plan)


def digest_file(path):
    """Hash a chart or profile without leaking the file contents."""
    digest = hashlib.sha256()
    with path.open("rb") as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def scale(record, count):
    """Change only a reviewed deployment's replica count."""
    command((*shared["KUBECTL"], "-n", record["ns"], "scale",
             "deployment/" + record["name"], f"--replicas={count}"))


def drain(work, plan):
    """Let the old kubelet unmount volumes before stopping its systemd unit."""
    if NATIVE_JOURNAL.exists():
        raise CutoverError("A Hostlier runtime migration has started. Refusing to stop K3s.")
    ready = work / "fused-host-drained"
    if not ready.exists():
        if cluster_identity() != plan["cluster"]:
            raise CutoverError("Refusing to drain a different K3s cluster.")
        config = read_json(work / "fused-site.json")
        tenants = tenant_names(config)
        _, live = inventory(tenants, plan["bridge"])
        expected = {(r["ns"], r["name"]) for r in plan["replicas"]}
        if {identity(d) for d in live if identity(d)[0] not in tenants} != expected:
            raise CutoverError("Source controllers changed after the snapshot.")
        for record in plan["replicas"]:
            scale(record, 0)
        deadline = time.monotonic() + 180
        while time.monotonic() < deadline:
            pods = kube("get", "pods", "-A", "-o", "json")["items"]
            if all(p["status"]["phase"] in ("Succeeded", "Failed") and not p["metadata"].get("deletionTimestamp")
                   for p in pods):
                break
            time.sleep(2)
        else:
            raise CutoverError("Old K3s still has live pods. Review the cluster before stopping it.")
        ready.mkdir()
        shared["sync_directory"](work)
    active = command((SYSTEMCTL, "is-active", UNIT), ok=(0, 3)).decode().strip()
    if active != "inactive" and cluster_identity() != plan["cluster"]:
        raise CutoverError("Refusing to stop a different K3s cluster.")
    command((SYSTEMCTL, "disable", "--now", UNIT), timeout=180)
    # KillMode=process can retain K3s's own containerd after the kubelet exits.
    # Only the reviewed k3s.service cgroup is eligible. Never run k3s-killall or alter host firewall rules.
    cgroup = Path("/sys/fs/cgroup/system.slice/k3s.service/cgroup.procs")
    if cgroup.exists() and cgroup.read_text().strip():
        command((SYSTEMCTL, "kill", "--kill-whom=all", "--signal=SIGTERM", UNIT))
        deadline = time.monotonic() + 30
        while cgroup.exists() and cgroup.read_text().strip():
            if time.monotonic() >= deadline:
                raise CutoverError("Old K3s still has processes in its systemd cgroup.")
            time.sleep(1)
    active = command((SYSTEMCTL, "is-active", UNIT), ok=(0, 3)).decode().strip()
    if active != "inactive":
        raise CutoverError("The old K3s service is not inactive.")


def quarantined_k3s(work):
    """Read only the completed native quarantine record for the original K3s tree."""
    raw = command(("/usr/local/bin/hostlier-controller", "migrate", "prepare", "status",
                   "--state-dir", str(NATIVE_JOURNAL.parent), "--backup-dir", str(work / "preparation")))
    record = json.loads(raw)
    identifier = record["id"]
    if (record["phase"] != "completed" or record["plan"]["backupDirectory"] != str(work / "preparation")
            or not re.fullmatch(r"[a-f0-9]+", identifier)):
        raise CutoverError("Expected the completed native K3s quarantine for this cutover.")
    expected = Path(str(K3S) + ".hostlier-quarantine-" + identifier)
    matches = [Path(item["quarantine"]) for item in record["retainedAssets"] if item["path"] == str(K3S)]
    if matches != [expected] or not expected.is_dir() or expected.resolve() != expected:
        raise CutoverError("The retained K3s tree is missing or redirected.")
    return expected


def copy_volume(source, destination):
    """Copy and compare cold bytes before publishing a target directory."""
    if source.resolve(strict=True) != source or not source.is_dir():
        raise CutoverError("Retained PVC directory is missing or redirected.")
    if destination.parent.resolve(strict=True) != destination.parent:
        raise CutoverError("Replacement PVC storage directory is redirected.")
    if destination.exists() or destination.is_symlink():
        if destination.resolve(strict=True) != destination or not destination.is_dir():
            raise CutoverError("Replacement PVC directory is invalid.")
        require_equal_volume(source, destination)
        return
    with tempfile.TemporaryDirectory(prefix=".fused-restore-", dir=destination.parent) as temporary:
        payload = Path(temporary) / "payload"
        command((*RSYNC, "--", str(source) + "/", str(payload) + "/"), timeout=900)
        require_equal_volume(source, payload)
        if destination.exists() or destination.is_symlink():
            raise CutoverError("Replacement PVC directory appeared during the copy.")
        os.rename(payload, destination)
    shared["sync_directory"](destination.parent)


def require_equal_volume(source, target):
    """Verify bytes, ownership, ACLs, xattrs, and removed/extra paths without changing either copy."""
    differences = command((*RSYNC, "--checksum", "--dry-run", "--itemize-changes", "--delete",
                           "--", str(source) + "/", str(target) + "/"), timeout=900)
    if differences.strip():
        raise CutoverError(f"Copied PVC differs from retained data: {target.name}.")


def create_owned(obj, marker):
    """Create missing objects and refuse to overwrite any other owner's resource."""
    ns, name = identity(obj)
    kind = obj["kind"].lower()
    # Older snapshots can contain the source CA, which the target generates itself.
    if kind == "configmap" and name == "kube-root-ca.crt":
        return
    existing = lookup(kind, name, ns)
    if existing is None:
        desired = copy.deepcopy(obj)
        desired["metadata"].setdefault("annotations", {})[ANNOTATION] = marker
        kube("create", "-f", "-", value=desired)
        return
    if existing["metadata"].get("annotations", {}).get(ANNOTATION) != marker:
        raise CutoverError(f"Refusing to overwrite existing {kind} {ns}/{name}.")
    if kind in ("persistentvolume", "persistentvolumeclaim", "service"):
        verify_binding_spec(obj, existing)
    fields = {"secret": ("type", "data"), "configmap": ("data", "binaryData")}.get(kind, ())
    if any(obj.get(key) != existing.get(key) for key in fields):
        raise CutoverError(f"Existing {kind} {ns}/{name} differs from the site snapshot.")


def verify_binding_spec(desired, actual):
    """Prevent an owned-name retry from accepting a different storage or service binding."""
    spec, current = desired["spec"], actual["spec"]
    fields = {"PersistentVolume": ("local", "nodeAffinity", "storageClassName", "capacity",
                                   "accessModes", "volumeMode", "persistentVolumeReclaimPolicy"),
              "PersistentVolumeClaim": ("volumeName", "storageClassName", "resources", "accessModes", "volumeMode"),
              "Service": ("clusterIP", "type", "selector")}[desired["kind"]]
    if any(spec[key] != current.get(key) for key in fields if key in spec):
        raise CutoverError(f"Existing {desired['kind']} has a different binding.")
    if desired["kind"] == "PersistentVolume" and any(
        current.get("claimRef", {}).get(key) != value for key, value in spec["claimRef"].items()
    ):
        raise CutoverError("Existing PV refers to a different claim.")


def volume_objects(tenant, destination, node):
    """Prebind a retained local PV and its PVC using only the original names and requested storage."""
    ns = tenant["namespace"]["metadata"]["name"]
    name = tenant["pvc"]
    volume = tenant["volume"]
    spec = volume["spec"]
    need_node_affinity(spec, node)
    if spec["claimRef"]["namespace"] != ns or spec["claimRef"]["name"] != name:
        raise CutoverError("Retained volume claim does not match its tenant.")
    labels = tenant["secret"]["metadata"]["labels"]
    pv_spec = {key: spec[key] for key in ("capacity", "accessModes", "storageClassName", "nodeAffinity")}
    pv_spec.update({
        "volumeMode": "Filesystem", "persistentVolumeReclaimPolicy": "Retain",
        "claimRef": {"namespace": ns, "name": name}, "local": {"path": str(destination)},
    })
    pv = {"apiVersion": "v1", "kind": "PersistentVolume", "metadata": {"name": volume["name"]}, "spec": pv_spec}
    pvc = {
        "apiVersion": "v1", "kind": "PersistentVolumeClaim",
        "metadata": {"name": name, "namespace": ns, "labels": labels},
        "spec": {"resources": {"requests": {"storage": volume["request"]}}, "accessModes": ["ReadWriteOnce"],
                 "storageClassName": "local-path", "volumeMode": "Filesystem", "volumeName": volume["name"]},
    }
    return pv, pvc


def install_chart(work, item):
    """Install the saved release once with the original chart and values."""
    package = work / "fused-host-charts" / item["chart"]
    if not ARTIFACT.fullmatch(item["chart"]) or digest_file(package) != item["sha256"]:
        raise CutoverError("Saved Helm package failed checksum verification.")
    name, namespace = item["name"], item["namespace"]
    values = item["values"]
    receipt = work / "provisioner-image-digest"
    if name == PROVISIONER and receipt.exists():
        digest = private_bytes(receipt, 128).decode().strip()
        if not re.fullmatch(r"sha256:[a-f0-9]{64}", digest):
            raise CutoverError("Invalid recovered provisioner image digest.")
        values = copy.deepcopy(values)
        image = values["image"]
        if not re.fullmatch(r"[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}", image["tag"]):
            raise CutoverError("Expected an original provisioner image tag for the recovered digest.")
        image["tag"] += "@" + digest
        image["pullPolicy"] = "IfNotPresent"
    rows = [r for r in json.loads(helm("list", "-n", namespace, "-o", "json")) if r["name"] == name]
    if rows:
        if (rows[0]["status"] != "deployed" or rows[0]["chart"] + ".tgz" != item["chart"]
                or release_values(name, namespace) != values):
            raise CutoverError(f"Existing Helm release {name} differs from the snapshot.")
        return
    helm("install", name, str(package), "-n", namespace, "-f", "-", "--atomic", "--wait", "--timeout", "5m",
         input_data=json.dumps(values).encode(), timeout=360)


def verify_volume_binding(pv, pvc, marker):
    """Wait for Kubernetes to confirm both sides of the replacement claim."""
    namespace, name = identity(pvc)
    command((*shared["KUBECTL"], "-n", namespace, "wait", "--for=jsonpath={.status.phase}=Bound",
             "pvc/" + name, "--timeout=60s"), timeout=70)
    bound_pv = lookup("persistentvolume", pv["metadata"]["name"])
    bound_pvc = lookup("persistentvolumeclaim", name, namespace)
    for desired, bound in ((pv, bound_pv), (pvc, bound_pvc)):
        if (bound is None or bound["status"]["phase"] != "Bound"
                or bound["metadata"].get("annotations", {}).get(ANNOTATION) != marker):
            raise CutoverError("Replacement volume or claim is not bound to the cutover.")
        verify_binding_spec(desired, bound)
    if bound_pv["spec"]["claimRef"]["uid"] != bound_pvc["metadata"]["uid"]:
        raise CutoverError("Replacement volume points to a different claim UID.")


def target_host(work, plan, saved):
    """Restore storage, ingress and site workloads before Registry resumes tenants."""
    if cluster_identity() == plan["cluster"] or plan["cluster"] != saved["cluster"]:
        raise CutoverError("Refusing to restore onto the old or unmatched cluster.")
    target_node = node_name()
    if target_node != plan["node"]:
        raise CutoverError("Replacement node hostname differs from the local PVC owner.")
    old = quarantined_k3s(work)
    restore_profiles(plan["profiles"])
    STORAGE.mkdir(exist_ok=True)
    seen = set()
    for tenant in saved["tenants"]:
        leaf = local_leaf(tenant["volume"]["spec"])
        if leaf in seen:
            raise CutoverError("Multiple tenants refer to the same storage directory.")
        seen.add(leaf)
        path = STORAGE / leaf
        pv, pvc = volume_objects(tenant, path, target_node)
        copy_volume(old / "storage" / leaf, path)
        for obj in (pv, pvc):
            create_owned(obj, saved["id"])
        verify_volume_binding(pv, pvc, saved["id"])
    command((SYNC, "-f", str(STORAGE)), timeout=300)
    for obj in plan["provisionerObjects"]:
        create_owned(obj, saved["id"])
    for item in plan["charts"]:
        install_chart(work, item)
    for obj in plan["bridgeObjects"]:
        create_owned(obj, saved["id"])
    verify_host(plan)


def verify_host(plan):
    """Check rollouts, original NodePorts and the TLS route used by Registry."""
    for ns, name in (PROVISIONER_DEP, (plan["bridge"], "app"), ("kube-system", "traefik")):
        command((*shared["KUBECTL"], "-n", ns, "rollout", "status", "deployment/" + name,
                 "--timeout=120s"), timeout=125)
    expected = next(obj for obj in plan["bridgeObjects"] if obj["kind"] == "Deployment")
    bridge = lookup("deployment", "app", plan["bridge"])
    if bridge is None or image_set(bridge) != image_set(expected):
        raise CutoverError("Restored Bridge Registry is running a different image.")
    service = kube("get", "service", "traefik", "-n", "kube-system", "-o", "json")["spec"]
    if service["type"] != "NodePort" or {p["nodePort"] for p in service["ports"]} != {30080, 30443}:
        raise CutoverError("Traefik did not restore the existing Nginx upstream ports.")
    ingress = kube("get", "ingressclass", "traefik", "-o", "json")
    if ingress["spec"]["controller"] != "traefik.io/ingress-controller":
        raise CutoverError("Restored IngressClass has the wrong controller.")
    slices = kube("get", "endpointslices", "-n", plan["bridge"], "-l", "kubernetes.io/service-name=app", "-o", "json")
    if not any(e["conditions"].get("ready") for s in slices["items"] for e in s.get("endpoints", [])):
        raise CutoverError("Bridge Registry has no ready service endpoints.")
    command(("/usr/bin/curl", "--fail", "--silent", "--max-time", "10", "--output", "/dev/null",
             "--resolve", "provisioner.run.usefused.com:443:127.0.0.1",
             "https://provisioner.run.usefused.com/health/ready"))


def main():
    """Handle the site's private cutover stages without invoking a production migration directly."""
    if os.geteuid() or len(sys.argv) != 3:
        raise CutoverError("Run as root with a stage and the private cutover workspace.")
    stage, location = sys.argv[1:]
    work = Path(location)
    if work.resolve(strict=True) != work or work.stat().st_uid != 0 or work.stat().st_mode & 0o077:
        raise CutoverError("Use a canonical root-owned private workspace.")
    os.umask(0o077)
    config = read_json(work / "fused-site.json")
    if stage in ("check", "snapshot"):
        plan = stage_plan(config)
        if stage == "snapshot":
            snapshot_host(work, plan)
        return
    plan = read_json(work / BACKUP)
    if stage == "quiesce":
        drain(work, plan)
    elif stage == "target":
        target_host(work, plan, read_json(work / shared["SNAPSHOT"]))
    elif stage == "verify":
        verify_host(plan)
        if config.get("verifyDataHook"):
            verifier = shared["trusted_file"](Path(config["verifyDataHook"]), private=False)
            command((str(verifier), str(work)), timeout=180)
    elif stage == "rollback-scale":
        if cluster_identity() != plan["cluster"]:
            raise CutoverError("Start the restored original cluster before restoring its deployment replicas.")
        for record in plan["replicas"]:
            scale(record, record["count"])
    else:
        raise CutoverError("Unknown Fused host cutover stage.")


if __name__ == "__main__":
    try:
        main()
    except CutoverError as error:
        sys.exit(f"Fused host cutover: {error}")
    except (OSError, ValueError, KeyError, TypeError, subprocess.TimeoutExpired):
        sys.exit("Fused host cutover: input or host operation failed. Inspect the protected workspace.")
