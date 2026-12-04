# Local integration tests

For fresh K3s VM installs, fleet handoff, and idle scaling tests, use [VM_TESTS.md](VM_TESTS.md).

## Isolated k3s resource gate

Inside a disposable Linux k3s server, run:

```sh
HOSTLIER_LIVE_K3S_RESOURCES=1 \
go test ./internal/resources -run TestLiveK3sResources -v -count=1 -timeout=30m
```

A Go test binary may instead be cross-compiled with `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go test -c ./internal/resources`, copied into the disposable VM, and run with the same environment variable and `-test.run TestLiveK3sResources -test.v -test.timeout 30m`. The test needs the installed `/usr/local/bin/k3s` and protected `/etc/rancher/k3s/k3s.yaml`. It creates its own temporary state directory and uniquely owned namespaces; it does not edit the installed controller state or Caddy routes.

## k3s scaling, agents, and Nginx gates

Inside a disposable installed k3s fixture:

```sh
HOSTLIER_K3S_SCALING_FAULTS=1 HOSTLIER_CADDY_BINARY=/usr/bin/caddy \
go test ./test/e2e -run '^TestK3sScalingCapacityAndRollback$' -v -count=1

HOSTLIER_K3S_SCALING_FAULTS=1 HOSTLIER_CADDY_BINARY=/usr/bin/caddy \
go test ./test/e2e -run '^TestK3sScalingProcessCrash$' -v -count=1

HOSTLIER_AGENT_E2E=k3s HOSTLIER_CADDY_BINARY=/usr/bin/caddy \
go test ./test/e2e -run '^TestAgentGroups$' -v -count=1

HOSTLIER_NGINX_E2E=1 \
go test ./internal/nginx -run TestLiveNginxRoutingTLSAndReload -v -count=1
```

After establishing the installed VM fixture described in [VM_TESTS.md](VM_TESTS.md), copy both `installed_vm.py` and `scaling_vm.py` to `/tmp` in that VM. Run `sudo python3 /tmp/scaling_vm.py exercise k3s`, then `zero`, stop/start the VM, copy both scripts back if `/tmp` was cleared, run `verify-zero`, and finally `up`.

For controller recovery, follow [the offline backup/restore procedure](../../docs/controller-recovery.md), retaining the stopped original metadata separately and restoring into its original absolute path. Then run `installed_vm.py verify k3s` to independently check authenticated app access, services, protected logs and existing database data.
