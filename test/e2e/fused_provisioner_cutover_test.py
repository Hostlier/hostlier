"""Exercise the Registry adapter without using credentials or a running cluster."""

import base64
import hashlib
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import MagicMock, patch

ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location("fused_cutover", ROOT / "scripts/fused-provisioner-cutover.py")
cutover = importlib.util.module_from_spec(spec)
spec.loader.exec_module(cutover)

SNAPSHOT_ID = "e10e8309-f447-4c27-a43f-7de629ec4e71"


def secret(kind, namespace, identity):
    """Build synthetic Secret data with every product identity key."""
    return {
        "type": "Opaque",
        "metadata": {
            "name": f"{kind}-runtime", "namespace": namespace,
            "labels": {cutover.DEPLOYMENT: identity},
        },
        "data": {key: base64.b64encode(key.encode()).decode() for key in cutover.REQUIRED[kind]},
    }


class CutoverTests(unittest.TestCase):
    """Cover identity, block conditions and operation retries."""

    def test_required_product_identity(self):
        """Incomplete credentials fail before a snapshot can authorize shutdown."""
        for kind, required in cutover.REQUIRED.items():
            item = secret(kind, "tenant", "dep_test")
            cutover.compatible_secret(item, kind, "tenant", "dep_test")
            item["data"].pop(required[-1])
            with self.assertRaisesRegex(cutover.CutoverError, required[-1]):
                cutover.compatible_secret(item, kind, "tenant", "dep_test")

    def test_seed_reuses_secret_without_overwriting(self):
        """A different existing database or license cannot be replaced on replay."""
        labels = {cutover.OWNER: cutover.OWNER_VALUE, cutover.DEPLOYMENT: "dep_test"}
        namespace = {"metadata": {"name": "tenant", "labels": labels}}
        original = secret("engine", "tenant", "dep_test")
        tenant = {"namespace": namespace, "secret": original, "id": "dep_test", "kind": "engine"}
        with patch.object(cutover, "kube", side_effect=[None, None, None, None]) as kube:
            cutover.seed(tenant)
            self.assertEqual(kube.call_args_list[3].kwargs["value"], original)
        foreign = secret("engine", "tenant", "dep_test")
        foreign["data"]["FUSED_DATABASE_URL"] = base64.b64encode(b"different").decode()
        with patch.object(cutover, "kube", side_effect=[namespace, foreign]) as kube:
            with self.assertRaisesRegex(cutover.CutoverError, "different runtime Secret"):
                cutover.seed(tenant)
            self.assertEqual(kube.call_count, 2)

    def test_restore_order_and_source_fence(self):
        """The old cluster must stay untouched and claims must exist before Registry resume."""
        tenant = {"id": "dep_test", "kind": "engine", "volume": {"request": "1Gi"},
                  "image": "engine:1", "generation": 1}
        saved = {"id": SNAPSHOT_ID, "cluster": "old-cluster", "tenants": [tenant]}
        claim = {"spec": {"resources": {"requests": {"storage": "1Gi"}}}}
        events = []
        with tempfile.TemporaryDirectory() as work:
            work = Path(work)
            (work / "fused-tenants-suspended").mkdir()
            with (
                patch.object(cutover, "private_bytes", side_effect=lambda path: (
                    json.dumps(saved).encode() if path.name == cutover.SNAPSHOT else path.read_bytes()
                )),
                patch.object(cutover, "load_site", return_value=(["dep_test"], "registry", "token", "hook", set())),
                patch.object(cutover, "cluster_identity", return_value="old-cluster") as cluster,
                patch.object(cutover, "registry_request", return_value={
                    "status": "suspended", "runtime_image": "engine:1", "desired_generation": 1,
                }),
                patch.object(cutover, "seed", side_effect=lambda *_: events.append("seed")),
                patch.object(cutover, "host_stage", side_effect=lambda _, stage, __: events.append(stage)),
                patch.object(cutover, "tenant_claim", side_effect=lambda *_: events.append("claim") or claim),
                patch.object(cutover, "transition", side_effect=lambda *args: events.append(args[-1])),
            ):
                with self.assertRaisesRegex(cutover.CutoverError, "old Kubernetes cluster"):
                    cutover.run("restore", work)
                self.assertEqual(events, [])
                cluster.return_value = "new-cluster"
                cutover.run("restore", work)
                cutover.run("restore", work)
        self.assertEqual(events, ["seed", "target", "claim", "resume", "seed", "claim", "resume"])

    def test_retained_tenant_is_backed_up_only_when_explicitly_selected(self):
        identity = "dep_retained"
        namespace = "fused-dep-" + hashlib.sha256(identity.encode()).hexdigest()[:12]
        source = {"metadata": {"name": namespace, "labels": {cutover.DEPLOYMENT: identity}}}
        registry = {"status": "retained", "desired_generation": 5, "engine_image": "engine:5"}
        claim = {"metadata": {"uid": "claim-uid"}, "spec": {
            "volumeName": "pvc-data", "resources": {"requests": {"storage": "1Gi"}},
        }}
        volume = {"metadata": {"name": "pvc-data"}, "spec": {"claimRef": {"uid": "claim-uid"}}}
        with (
            patch.object(cutover, "registry_request", return_value=registry),
            patch.object(cutover, "verify_no_workload") as verify,
            patch.object(cutover, "tenant_claim", return_value=claim),
            patch.object(cutover, "kube", side_effect=[secret("engine", namespace, identity), volume]),
        ):
            with self.assertRaisesRegex(cutover.CutoverError, "must be ready"):
                cutover.capture_tenant(source, "registry", "token")
            captured = cutover.capture_tenant(source, "registry", "token", retained=True)
        verify.assert_called_once()
        self.assertTrue(captured["retained"])
        self.assertEqual(captured["volume"]["name"], "pvc-data")
        self.assertEqual(captured["secret"]["data"], secret("engine", namespace, identity)["data"])

    def test_retained_tenant_is_restored_without_resuming(self):
        parked = {"id": "dep_retained", "kind": "engine", "image": "engine:5", "generation": 5,
                  "namespace": {"metadata": {"name": "parked"}}, "retained": True}
        active = {"id": "dep_active", "kind": "engine", "image": "engine:3", "generation": 3,
                  "namespace": {"metadata": {"name": "active"}}}
        tenants = [parked, active]
        ids = [tenant["id"] for tenant in tenants]
        saved = {"id": SNAPSHOT_ID, "cluster": "old", "tenants": tenants}

        def registry(_, __, tenant):
            return {"status": "retained" if tenant.get("retained") else "suspended",
                    "runtime_image": tenant["image"], "desired_generation": tenant["generation"]}

        with tempfile.TemporaryDirectory() as directory:
            work = Path(directory)
            with (
                patch.object(cutover, "private_bytes", side_effect=lambda path: (
                    json.dumps(saved).encode() if path.name == cutover.SNAPSHOT else path.read_bytes()
                )),
                patch.object(cutover, "load_site", return_value=(ids, "registry", "token", "hook", {parked["id"]})),
                patch.object(cutover, "cluster_identity", return_value="old") as cluster,
                patch.object(cutover, "source_namespaces"),
                patch.object(cutover, "registry_request", side_effect=registry),
                patch.object(cutover, "kube"),
                patch.object(cutover, "check_secret_matches"),
                patch.object(cutover, "verify_no_workload") as workload,
                patch.object(cutover, "host_stage"),
                patch.object(cutover, "verify_https") as https,
                patch.object(cutover, "transition") as transition,
                patch.object(cutover, "tenant_claim") as claim,
                patch.object(cutover, "restore_target", side_effect=lambda *_: (
                    (work / cutover.TARGET).write_text('{"cluster":"new"}')
                )) as restore,
            ):
                cutover.run("quiesce", work)
                cluster.return_value = "new"
                cutover.run("restore", work)
                cutover.run("verify", work)
        self.assertEqual([(call.args[0]["id"], call.args[-1]) for call in transition.call_args_list],
                         [("dep_active", "suspend"), ("dep_active", "resume")])
        restore.assert_called_once_with(work, "hook", "new", tenants)
        https.assert_called_once_with(active, "registry", "token")
        claim.assert_called_once_with(parked)
        self.assertEqual(workload.call_count, 3)

    def test_replays_same_idempotency_key_and_polls_in_progress(self):
        """Repeated requests use a stable key and in-progress mutations are observed."""
        tenant = {"kind": "engine", "id": "dep_test", "image": "engine:1", "generation": 1}
        ready = {"status": "ready", "runtime_image": "engine:1", "desired_generation": 1}
        suspended = dict(ready, status="suspended")
        actions = []
        with patch.object(cutover, "registry_request") as request:
            for unused in range(2):
                request.side_effect = [ready, suspended]
                cutover.transition(tenant, "registry", "token", SNAPSHOT_ID, "suspend")
                actions.append(request.call_args.args)
            self.assertEqual(actions[0][-2:], actions[1][-2:])
            request.reset_mock()
            request.side_effect = [dict(ready, status="suspending"), suspended]
            with patch.object(cutover.time, "sleep"):
                cutover.transition(tenant, "registry", "token", SNAPSHOT_ID, "suspend")
            self.assertTrue(all(len(call.args) == 3 for call in request.call_args_list))

    def test_registry_client_uses_existing_product_route(self):
        """Only the product-specific HTTPS endpoint receives the admin token."""
        opener = MagicMock()
        response = opener.open.return_value.__enter__.return_value
        response.read.return_value = b'{"deployment_id":"dep_test","status":"resuming"}'
        tenant = {"kind": "threadify", "id": "dep_test"}
        with patch.object(cutover.urllib.request, "build_opener", return_value=opener):
            cutover.registry_request("https://registry.example", "demo-token", tenant, "resume", "op")
        request = opener.open.call_args.args[0]
        self.assertEqual(request.full_url, "https://registry.example/admin/threadify-deployments/dep_test/resume")
        self.assertEqual(request.get_header("Authorization"), "Bearer demo-token")
        self.assertEqual(request.get_header("Idempotency-key"), "op")

    def test_inventory_must_match_reviewed_deployment_ids(self):
        """An unreviewed provisioned tenant blocks the entire snapshot."""
        inventory = {"items": [{"metadata": {"labels": {cutover.DEPLOYMENT: "unreviewed"}}}]}
        with patch.object(cutover, "kube", return_value=inventory):
            with self.assertRaisesRegex(cutover.CutoverError, "namespace inventory"):
                cutover.capture(["dep_test"], "registry", "token")


if __name__ == "__main__":
    unittest.main()
