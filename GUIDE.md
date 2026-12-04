# Hostlier guides

Start with setup, then open the guide for what you want to do next.

In the terminal, use `hostlier --help` for the command index, `hostlier app --help` for application actions, and `hostlier app deploy --help` for deployment options. Use `hostlier server --help` for server management and `hostlier access --help` for access and approvals. Existing direct commands such as `hostlier deploy` remain supported. Full offline guides and configuration examples are available with `hostlier skills show COMMAND`.

## Get started

1. [Build the CLI and server bundle](docs/guides/build.md).
2. [Install on your server](docs/guides/install.md).
3. [Connect your laptop](docs/guides/connect.md).
4. [Configure domains](docs/guides/domains.md), including [private VPN/VPC-only domains](docs/guides/private-domains.md).
5. [Initialize an app, Compose project, or monorepo](docs/guides/init.md).
6. [Deploy and update an app](docs/guides/deploy.md).

## Keep building

- [`.hostlier` schema reference](docs/guides/schema.md) ([JSON Schema](schema/hostlier.schema.json))
- [Deploy private images using your server’s Docker login](docs/guides/private-images.md).

- [Scale and monitor apps](docs/guides/scale-and-monitor.md).
- [Add databases and bind credentials](docs/guides/databases.md).
- [Compose products and workflows](docs/guides/products-and-workflows.md).
- [Build and run Go workflows with the unified SDK](docs/guides/go-workflows.md).
- [Schedule standalone cron jobs](docs/guides/cron.md).
- [Install coding-agent skills](docs/guides/coding-agents.md).
- [Deploy agents and sidecars](docs/agent-deployments.md).

## Server operations

- [Reuse existing Docker and Nginx](docs/nginx-coexistence.md).
- [Device access, hardware approval, and deployment windows](docs/email-device-auth.md).
- [Database backups and recovery](docs/database-recovery.md).
- [Controller backup and restore](docs/controller-recovery.md).
- [Dashboard](docs/observatory.md).

[Validation and current limits](VALIDATION.md) · [Architecture](IMPLEMENTATION.md) · [Back to the README](README.md)

## Controller maintenance and runtime migration

- [Update controllers and preview migrations with your saved login](docs/controller-maintenance.md).
- [Migrate Docker applications and data to k3s with backup and rollback](docs/runtime-migration.md).
