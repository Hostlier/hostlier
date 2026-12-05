# Hostlier guides

Guides are ordered from what you need on day one to what you need for unusual or large setups. Read top to bottom the first time; jump to a level later.

| Level | You are… |
| --- | --- |
| 1. Get started | putting your first app online |
| 2. Everyday use | running, updating and looking after apps |
| 3. Workload types | building something other than a plain web service |
| 4. Access and security | deciding who and what can reach your apps and server |
| 5. Advanced operations | running several apps, servers or recovery plans |
| 6. Extending Hostlier | writing packages or building Hostlier itself |

## 1. Get started

1. [Install on your server](install.md)
2. [Connect your laptop](connect.md) ([from Windows](windows.md))
3. [Initialize an app](init.md)
4. [Deploy and update](deploy.md)
5. [Domains and routes](domains.md)
6. [Logs](logs.md)

## 2. Everyday use

- [App lifecycle: start, stop, restart, roll back, delete](app-lifecycle.md)
- [Scale and monitor](scale-and-monitor.md)
- [Convert Docker Compose](compose.md)
- [Deploy local containers](container-deploy.md)
- [Private images](private-images.md)
- [Databases and bindings](databases.md)
- [Automatic cleanup](cleanup.md)

## 3. Workload types

- [Named endpoints and managed files](endpoints.md)
- [Functions](functions.md)
- [Scheduled jobs (cron)](cron.md)
- [Memory controllers](memory.md)
- [Browser and computer sidecars](sandbox-sidecars.md)
- [Minion apps](minion.md)
- [Products and workflows](products-and-workflows.md)
- [Go workflows and activities](go-workflows.md)
- [Coding-agent skills](coding-agents.md)

## 4. Access and security

- [Controller access](controller-access.md)
- [Approvals, devices and credentials](approvals-and-credentials.md)
- [Invite-only apps](invite-access.md)
- [Container security](container-security.md)
- [Private domains (VPN/VPC only)](private-domains.md)
- [Traffic policies](traffic-policies.md)
- [Server SSH](server-ssh.md)

## 5. Advanced operations

- [Autoscaling](autoscaling.md)
- [Swarms](swarms.md)
- [Backup and recovery](backup-and-recovery.md)
- [Diagnostics: doctor, telemetry, hosts](diagnostics.md)
- [Fused integration](fused.md)
- [Publish a local app through Fused Bridge](bridge-tunnels.md)

## 6. Extending Hostlier

- [Local package init hooks](package-init.md)
- [Project package hooks](package-project.md)
- [Controller package deploy hooks](package-deploy.md)
- [Build and test Hostlier](build.md)

## Reference

- [`.hostlier` schema reference](schema.md) — every property in one place
