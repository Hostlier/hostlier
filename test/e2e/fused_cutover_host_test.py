"""Exercise the Fused host hook with synthetic Kubernetes and native migration records."""

import copy
import importlib.util
import json
from pathlib import Path
import shutil
import tempfile
import unittest
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location("fused_host", ROOT / "scripts/fused-cutover-host.py")
host = importlib.util.module_from_spec(spec)
spec.loader.exec_module(host)
BRIDGE = "hosting-00000000-1111-2222-3333-444444444444"
TENANT = "fused-dep-1234567890ab"


def deployment(namespace, name, image="registry.example/app:1"):
    return {
        "metadata": {"namespace": namespace, "name": name},
        "spec": {"template": {"spec": {"containers": [{"image": image}]}}},
    }


def tenant():
    return {
        "namespace": {"metadata": {"name": TENANT}},
        "pvc": "engine-data",
        "secret": {"metadata": {"labels": {"fused.dev/deployment-id": "dep_sample"}}},
        "volume": {
            "name": "pvc-original", "request": "2Gi", "spec": {
                "claimRef": {"namespace": TENANT, "name": "engine-data", "uid": "source-only"},
                "local": {"path": str(host.STORAGE / "pvc-original")},
                "storageClassName": "local-path",
                "accessModes": ["ReadWriteOnce"], "capacity": {"storage": "2Gi"},
                "nodeAffinity": {"required": {"nodeSelectorTerms": [
                    {"matchExpressions": [{"key": host.LABEL, "operator": "In", "values": ["node-1"]}]},
                ]}},
            },
        },
    }


class FusedHostTests(unittest.TestCase):
    def test_local_path_provisioner_directory_with_namespace_and_claim(self):
        spec = tenant()["volume"]["spec"]
        leaf = f"pvc-00000000-1111-2222-3333-444444444444_{TENANT}_engine-data"
        spec["local"]["path"] = str(host.STORAGE / leaf)
        self.assertEqual(host.local_leaf(spec), leaf)
        for unsafe in ("/etc/engine-data", f"{host.STORAGE}/../{leaf}", f"{host.STORAGE}//{leaf}"):
            spec["local"]["path"] = unsafe
            with self.subTest(path=unsafe), self.assertRaisesRegex(host.CutoverError, "local-path storage"):
                host.local_leaf(spec)

    def test_inventory_rejects_a_standalone_running_pod(self):
        workloads = [deployment(ns, name) for ns, name in host.SYSTEM_DEPLOYMENTS | {host.PROVISIONER_DEP}]
        workloads += [deployment(TENANT, "engine"), deployment(BRIDGE, "app", host.BRIDGE_IMAGE + "a" * 64)]
        pod = {"metadata": {"namespace": "default", "name": "another-product"}, "status": {"phase": "Running"}}
        with patch.object(host, "kube", side_effect=[{"items": workloads}, {"items": []}, {"items": [pod]}]):
            with self.assertRaisesRegex(host.CutoverError, "Unreviewed live Kubernetes pod"):
                host.inventory({TENANT})
        with patch.object(host, "kube", side_effect=[{"items": workloads}, *[{"items": []} for _ in range(6)]]):
            bridge, items = host.inventory({TENANT})
            self.assertEqual(host.identity(bridge), (BRIDGE, "app"))
            self.assertEqual(items, workloads)

    def test_collect_namespace_inputs_without_list_item_type_metadata(self):
        namespace = {"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": BRIDGE, "uid": "old"}}
        secret = {"metadata": {"name": "pull", "namespace": BRIDGE}, "type": "kubernetes.io/dockerconfigjson"}
        with patch.object(host, "kube", side_effect=[namespace, {"items": [secret]}]):
            result = host.namespace_inputs(BRIDGE, ("secrets",))
        self.assertNotIn("uid", result[0]["metadata"])
        self.assertEqual(result[1]["apiVersion"], "v1")
        self.assertEqual(result[1]["kind"], "Secret")

    def test_restore_leaves_the_replacement_cluster_ca_to_kubernetes(self):
        namespace = {"kind": "Namespace", "metadata": {"name": BRIDGE}}
        generated = {"kind": "ConfigMap", "metadata": {"name": "kube-root-ca.crt", "namespace": BRIDGE}}
        app_config = {"metadata": {"name": "settings", "namespace": BRIDGE}}
        with patch.object(host, "kube", side_effect=[namespace, {"items": [generated, app_config]}]):
            inputs = host.namespace_inputs(BRIDGE, ("configmaps",))
        self.assertEqual([obj["metadata"]["name"] for obj in inputs], [BRIDGE, "settings"])
        with patch.object(host, "lookup") as lookup:
            host.create_owned(generated, "cutover")
        lookup.assert_not_called()

    def test_drain_refuses_to_touch_a_running_replacement(self):
        with tempfile.TemporaryDirectory() as tmp:
            work = Path(tmp)
            (work / "fused-host-drained").mkdir()
            with patch.object(host, "NATIVE_JOURNAL", work / "migration.json"), \
                 patch.object(host, "cluster_identity", return_value="new"), \
                 patch.object(host, "command", return_value=b"active") as command:
                with self.assertRaisesRegex(host.CutoverError, "different K3s cluster"):
                    host.drain(work, {"cluster": "old"})
                command.assert_called_once_with((host.SYSTEMCTL, "is-active", host.UNIT), ok=(0, 3))

    def test_quarantine_matches_native_journal_schema(self):
        with tempfile.TemporaryDirectory() as tmp:
            work = Path(tmp).resolve()
            source = work / "k3s"
            retained = work / "k3s.hostlier-quarantine-a1b2"
            retained.mkdir()
            journal = {"id": "a1b2", "phase": "completed", "plan": {"backupDirectory": str(work / "preparation")},
                       "retainedAssets": [{"path": str(source), "quarantine": str(retained)}]}
            with patch.object(host, "K3S", source), patch.object(host, "command") as command:
                command.return_value = json.dumps(journal).encode()
                self.assertEqual(host.quarantined_k3s(work), retained)
                journal["retainedAssets"][0]["quarantine"] = str(work)
                command.return_value = json.dumps(journal).encode()
                with self.assertRaisesRegex(host.CutoverError, "retained K3s tree"):
                    host.quarantined_k3s(work)

    def test_volume_copy_verifies_bytes_and_never_overwrites_a_retry(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            old, new = root / "original", root / "replacement"
            old.mkdir()
            (old / "nats-data").write_bytes(b"original")

            def rsync(args, **kwargs):
                source, target = map(Path, args[-2:])
                if "--dry-run" not in args:
                    shutil.copytree(source, target)
                    return b""
                return b"changed" if (source / "nats-data").read_bytes() != (target / "nats-data").read_bytes() else b""

            with patch.object(host, "command", side_effect=rsync):
                host.copy_volume(old, new)
                host.copy_volume(old, new)
                (new / "nats-data").write_bytes(b"new data")
                with self.assertRaisesRegex(host.CutoverError, "Copied PVC differs"):
                    host.copy_volume(old, new)
            self.assertEqual((old / "nats-data").read_bytes(), b"original")
            self.assertEqual((new / "nats-data").read_bytes(), b"new data")

    def test_prebound_claim_uses_new_uid_and_original_storage(self):
        sample = tenant()
        pv, pvc = host.volume_objects(sample, host.STORAGE / "pvc-original", "node-1")
        self.assertEqual(pv["spec"]["persistentVolumeReclaimPolicy"], "Retain")
        self.assertNotIn("uid", pv["spec"]["claimRef"])
        self.assertEqual(pvc["spec"]["volumeName"], "pvc-original")
        self.assertEqual(pvc["spec"]["resources"]["requests"]["storage"], "2Gi")
        with self.assertRaisesRegex(host.CutoverError, "node affinity"):
            host.volume_objects(sample, host.STORAGE / "pvc-original", "other-node")
        bound_pv, bound_pvc = copy.deepcopy((pv, pvc))
        for obj in (bound_pv, bound_pvc):
            obj["status"] = {"phase": "Bound"}
            obj["metadata"].update(uid="replacement-only", annotations={host.ANNOTATION: "cutover"})
        bound_pv["spec"]["claimRef"]["uid"] = "replacement-only"
        with patch.object(host, "command"), patch.object(host, "lookup", side_effect=[bound_pv, bound_pvc] * 2):
            host.verify_volume_binding(pv, pvc, "cutover")
            bound_pv["spec"]["claimRef"]["uid"] = "unexpected"
            with self.assertRaisesRegex(host.CutoverError, "different claim UID"):
                host.verify_volume_binding(pv, pvc, "cutover")

    def test_restore_order_and_source_fence(self):
        with tempfile.TemporaryDirectory() as tmp:
            work = Path(tmp)
            inputs = {"node": "node-1", "cluster": "old", "profiles": {}, "provisionerObjects": ["config"],
                      "charts": ["crds", "traefik", "provisioner"], "bridgeObjects": ["bridge"]}
            saved = {"id": "cutover", "cluster": "old", "tenants": [tenant()]}
            events = []
            with patch.object(host, "cluster_identity", side_effect=["old", "new"]), \
                 patch.object(host, "node_name", return_value="node-1"), \
                 patch.object(host, "quarantined_k3s", return_value=work / "retained"), \
                 patch.object(host, "STORAGE", work / "new"), \
                 patch.object(host, "local_leaf", return_value="pvc-original"), \
                 patch.object(host, "restore_profiles", side_effect=lambda *args: events.append("profiles")), \
                 patch.object(host, "copy_volume", side_effect=lambda *args: events.append("copy")), \
                 patch.object(host, "command", side_effect=lambda *args, **kwargs: events.append("flush")), \
                 patch.object(host, "create_owned", side_effect=lambda obj, _: events.append(
                     obj if isinstance(obj, str) else obj["kind"])), \
                 patch.object(host, "verify_volume_binding", side_effect=lambda *args: events.append("bound")), \
                 patch.object(host, "install_chart", side_effect=lambda _, item: events.append(item)), \
                 patch.object(host, "verify_host", side_effect=lambda *args: events.append("verify")):
                with self.assertRaisesRegex(host.CutoverError, "old or unmatched"):
                    host.target_host(work, inputs, saved)
                self.assertFalse(events)
                host.target_host(work, inputs, saved)
            self.assertEqual(events, ["profiles", "copy", "PersistentVolume", "PersistentVolumeClaim", "bound", "flush",
                                      "config", "crds", "traefik", "provisioner", "bridge", "verify"])

    def test_traefik_chart_keeps_image_class_and_ports(self):
        chart = {"old": "traefik", "name": "site-traefik", "source": "path", "namespace": "kube-system", "values": {}}
        rendered = b"""
kind: IngressClass
metadata:
  name: "traefik"
  labels:
    app: traefik
---
kind: Service
spec:
  ports:
    - name: web
      nodePort: 30080
    - name: websecure
      nodePort: 30443
---
kind: Deployment
spec:
  template:
    spec:
      containers:
        - name: traefik
          image: "registry.example/app:1"
"""
        with patch.object(host, "helm", return_value=rendered) as helm:
            live = deployment("kube-system", "traefik")
            host.review_chart(chart, live)
            helm.return_value = rendered.replace(b"30443", b"30444")
            with self.assertRaisesRegex(host.CutoverError, "original IngressClass and NodePorts"):
                host.review_chart(chart, live)

    def test_chart_snapshot_replays_without_repackaging(self):
        with tempfile.TemporaryDirectory() as tmp:
            work = Path(tmp)
            source = work / "local-chart"
            source.mkdir()
            plan = {"charts": [{"source": str(source), "chart": "provisioner-1.0.0.tgz"}]}

            def package(*args):
                (Path(args[-1]) / plan["charts"][0]["chart"]).write_bytes(b"chart-contents")

            with patch.object(host, "helm", side_effect=package) as helm, \
                 patch.object(host, "read_json", side_effect=lambda path: json.loads(path.read_bytes())):
                host.snapshot_host(work, plan)
                host.snapshot_host(work, plan)
                helm.assert_called_once()
                (work / "fused-host-charts" / plan["charts"][0]["chart"]).write_bytes(b"tampered")
                with self.assertRaisesRegex(host.CutoverError, "Saved chart differs"):
                    host.snapshot_host(work, plan)

    def test_profiles_reject_absolute_or_traversing_paths(self):
        for path in ("/etc/profile.json", "../profile.json", "team/../../profile.json", "team//profile.json"):
            with self.subTest(path=path), self.assertRaises(host.CutoverError):
                host.profile_path(path)
        self.assertEqual(host.profile_path("fused/worker.json"), Path("fused/worker.json"))


if __name__ == "__main__":
    unittest.main()
