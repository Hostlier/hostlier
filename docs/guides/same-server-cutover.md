# Replace an existing K3s cluster on a Hostlier Docker server

Use [the cutover runner](../../scripts/hostlier-cutover.sh) when the same Ubuntu server runs a Docker-backed Hostlier controller and a separate K3s cluster. The runner coordinates the existing Hostlier migration with the site's provisioning tool. Hostlier migrates its own Docker apps and persistent volumes, including Margin's storage sidecar. The site provisioning tool restores the workloads from the old K3s cluster. Fused and Threadify keep their existing remote PostgreSQL databases.

## Configure the site hook

Install a root-owned executable at an absolute path such as `/root/hostlier-cutover-site`. The runner calls it with two arguments, the stage and the private backup directory. The executable should invoke your existing site tools. Return zero after completing the stage and a nonzero status on failure. Completed stages are recorded locally. A command interrupted before its checkpoint can run again, so make each stage safe to repeat.

| Stage | What the executable must do |
| --- | --- |
| `check` | Read-only inventory and validation. Match the expected Fused and Threadify instance IDs and public hostnames, account for other workloads in the cluster, and verify that the saved provisioning inputs and the restore procedure cover every workload affected by the shutdown. |
| `snapshot` | Preserve and verify each instance's recreation inputs, including original encryption key, license key and database URL, image digest, provisioning identity, hostnames and how HTTPS is configured. Save secret values in protected storage that stays accessible when the old cluster is down. Verify the backup or secret references before returning success. |
| `quiesce` | Stop the reviewed workloads and shut down and disable the old K3s service using the site's existing procedure. Leave the old cluster files and its external provisioner records in place. The Hostlier prerequisite check still requires the old services, processes and mounts to be inactive. |
| `restore` | Recreate those workloads on the replacement K3s using the saved identities and original credentials. Restore routing and TLS for the original hostnames. Hostlier disables packaged Traefik and ServiceLB, so have the site provisioner connect to a configured ingress or the original host proxy. |
| `verify` | Check the original HTTPS URLs and application reads. Verify account and license continuity for Fused and Threadify, and a known stored object for Margin. A failing check keeps the run incomplete and may be rerun. |

The hook runs as root. Protect the executable and its parent directories against non-root writes. Supply credentials through protected files or a secret store. Keep secret values out of command arguments and logs. The runner discards `check` output and places the other stages' logs in the private backup directory.

## Fused Registry and fused-provisioner

Use the included [Fused Registry site hook](../../scripts/fused-provisioner-cutover.py) for the existing provisioner. It requires the reviewed list of Registry deployment IDs to match the provisioner-managed tenant namespaces on the source cluster. It saves each original Kubernetes runtime Secret, Registry deployment ID and generation, HTTPS and execution endpoints, and bound volume metadata. The archive contains credentials and belongs on private storage. The cutover suspends the existing Registry deployments. On the replacement cluster it creates their original namespaces and Secrets, verifies that their restored PVCs are bound, then resumes the same Registry deployments. PostgreSQL stays in place.

Install both executables on the server together, keeping their filenames.

```sh
sudo install -d -m 0755 /usr/local/sbin
sudo install -m 0755 scripts/fused-provisioner-cutover.py scripts/fused-cutover-host.py /usr/local/sbin/
```

In the private work directory, create a root-owned `fused-site.json` with mode `0600`.

```json
{
  "deploymentIDs": ["dep_ENGINE_ID", "dep_t_THREADIFY_ID"],
  "registryURL": "https://registry.usefused.com",
  "registryTokenFile": "/root/registry-admin-token",
  "hostHook": "/usr/local/sbin/fused-cutover-host.py"
}
```

Replace the sample IDs with the complete reviewed Registry inventory. On the server this hook was written for, that is four Fused Engine and three Threadify IDs. The root-owned token file must be private and contain only the Registry admin token.

For tenants already placed in Registry's `retained` state, add their IDs to `retainedDeploymentIDs` and keep them in `deploymentIDs`. The hook requires their compute and ingress to be absent, restores their Secrets and PVCs, and leaves them retained on the replacement cluster.

The included [host hook](../../scripts/fused-cutover-host.py) supports the single-node layout with Nginx in front of Traefik's loopback NodePorts `30080` and `30443`, the fused-provisioner Helm release, one separate Fused Bridge Registry deployment and Service, and one `local-path` PVC per tenant. It uses the source K3s chart cache, the installed release values, and the provisioner chart at `/var/www/ensync_dev/provisioner/deploy/helm/fused-provisioner`. Inventory and chart checks run before the outage.

The hook saves private site configuration, Helm packages, and required node-local seccomp profiles. After Registry suspends the tenants, it drains the reviewed deployments and stops the old K3s systemd unit. On the replacement cluster it copies each tenant's local data from the native quarantine, compares the copies, and verifies that their prebound PVCs refer to the correct restored PVs. It reinstalls Traefik and the provisioner, restores the Bridge Registry deployment and Service, and checks the ingress and site readiness before Registry resumes the tenants.

The included checks cover copied volume contents, the original Registry identity and HTTPS endpoints, and Bridge Registry service readiness. To require authenticated application reads or a known Margin object in final verification, set `verifyDataHook` to a trusted, root-owned executable that accepts the private work directory and exits nonzero if those checks fail.

## Plan and apply on the server

Use an installed `hostlier-controller` that supports `migrate prepare` and `migrate apply`. Create a new private directory outside Hostlier and K3s state for this run.

```sh
sudo install -d -m 0700 /var/backups/hostlier-site-cutover
sudo ./scripts/hostlier-cutover.sh plan \
  --work-dir /var/backups/hostlier-site-cutover \
  --site-hook /usr/local/sbin/fused-provisioner-cutover.py
```

This runs a read-only site inventory and the current Docker migration preview. Existing standard K3s assets are shown as pending preparation. Other migration blockers fail the preview. If the preview calls for disabling active swap, review the host's capacity and add `--disable-swap` to both commands. For the detailed site check result, run `sudo /usr/local/sbin/fused-provisioner-cutover.py check /var/backups/hostlier-site-cutover` directly.

After reviewing the preview and verifying the site restore procedure, run this in a terminal during the maintenance window.

```sh
sudo ./scripts/hostlier-cutover.sh apply \
  --work-dir /var/backups/hostlier-site-cutover \
  --site-hook /usr/local/sbin/fused-provisioner-cutover.py
```

The runner asks before the site backup and shutdown. Once the old cluster is cold, separately review the fingerprinted Hostlier preparation plan. Then approve the native runtime migration. Site restoration begins only after the migration journal reports success and both K3s and Hostlier are active. The runner retains all backups, original Docker volumes and quarantined cluster assets.

## Resume and recover

```sh
sudo ./scripts/hostlier-cutover.sh status --work-dir /var/backups/hostlier-site-cutover
```

Rerun `apply` with the same options and work directory to retry a failed site restore or verification. A completed runtime migration resumes only at the site restore and verification. A partial native preparation or migration stops the runner. Review the native journal and use the [recovery procedure](../runtime-migration.md#rollback-and-interruption-recovery). Restore host prerequisites only after reconciling any replacement K3s assets. The runner keeps the backups available for that decision.

If you abandon the cutover after Registry has suspended tenants, restore the old unit and cluster state before running these commands. Restore the source replica counts before resuming the same deployments from Registry.

```sh
sudo systemctl enable --now k3s.service
sudo /usr/local/sbin/fused-cutover-host.py rollback-scale /var/backups/hostlier-site-cutover
```

Keep the cutover workspace until you have verified the chosen cluster and the original HTTPS routes. If tenants wrote data after the replacement cluster resumed them, account for those writes before rolling back to the original PVCs.

Start any new cutover from a fresh work directory after restoring and resuming the original site. The previous work directory contains checkpoints and Registry operation IDs for the interrupted run.
