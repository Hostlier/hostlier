# Domains and routes

The server keeps a list of domains it may serve. Each app picks its own route (a hostname plus an optional path) inside one of those domains, and Hostlier issues HTTPS certificates for it. Use this guide to add domains and choose routes.

## Before you start

- A [connected laptop](connect.md).
- Access to your DNS provider. Hostlier doesn't create DNS records.

## Quick start

1. Add a wildcard DNS record pointing at your server, for example `*.apps.example.com`.
2. Check which domains the server accepts:

   ```sh
   hostlier domains list
   ```

3. Add another domain if needed:

   ```sh
   hostlier domains add apps.example.net
   ```

4. Use a route under it in `.hostlier` or on the command line:

   ```sh
   hostlier deploy --route shop.apps.example.net
   ```

## How it works

- **Domains** are stored in `/etc/hostlier/config.yaml` on the server. The installer adds your `--domain`.
- **A route is allowed** when its hostname equals a configured domain or is a subdomain of one. `shop.apps.example.com` and `apps.example.com` both match `apps.example.com`; `badapps.example.com` doesn't.
- **Paths.** A route can include a path, like `apps.example.com/analytics`. Several apps can share a hostname on different paths. The path is passed to your app unless `proxy.stripPrefix: true`.
- **DNS.** A wildcard record covers subdomains. The bare domain (used for path routes such as `apps.example.com/analytics`) needs its own record.
- **The controller hostname** (`hostlier.<domain>` by default) is reserved.
- **Changes are approved.** `domains add` and `domains remove` go through the normal approval flow and rewrite the config file atomically.

## Properties

`/etc/hostlier/config.yaml`:

```yaml
version: 1
domains:
  - apps.example.com
  - apps.example.net
```

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `version` **(required)** | integer | — | `1` | Config format. |
| `domains` **(required)** | string list | installer `--domain` | 1–256 unique DNS hostnames, each ≤ 253 chars with a dot; no scheme, wildcard, port, path or IP | Domains apps may use. |
| `private` | map | — | Keys must be listed in `domains` | Restrict a domain to VPN/VPC clients. See [Private domains](private-domains.md). |

Route format (in `.hostlier` `route`/`endpoint.route` or `--route`):

| Rule | Limit |
| --- | --- |
| Scheme | Optional `https://`; any other scheme is rejected. |
| Length | Up to 2048 characters. |
| Characters | No spaces, `\`, `?`, `#`, `@` or `%`. |
| Path | Normalized; no `.`/`..` segments or repeated `/`. Trailing `/` is trimmed. |

## Commands

| Command | Description |
| --- | --- |
| `hostlier domains list` | Show configured domains. |
| `hostlier domains add HOSTNAME [HOSTNAME...]` | Add one or more domains in one approved request. Space- or comma-separated. |
| `hostlier domains remove HOSTNAME` | Remove one domain. |

| Flag | Default | Description |
| --- | --- | --- |
| `--server NAME` | selected profile | Target controller. |

## Common pitfalls

**Route outside your domains.** `UNSUPPORTED_DOMAIN: Route hostname is outside supported domains`. Add the domain first.

**Wildcards in the domain list.** `INVALID_CONFIG: Domain must be a DNS hostname without a scheme, wildcard, port, or path`. Write `apps.example.com`, not `*.apps.example.com`. The wildcard belongs in DNS.

**Removing a domain that's in use.** `DOMAIN_IN_USE: Configured domains no longer authorize an active application` (or "an accepted deployment"). Move or delete those apps first. Deleted apps don't count.

**Removing a private domain.** `DOMAIN_PRIVATE`: remove its `private` settings from the config file and restart first.

**Edited the file by hand.** After editing `/etc/hostlier/config.yaml`, run `sudo systemctl restart hostlier.service`. Until then, `domains add`/`remove` fail with `CONFIG_CHANGED: Server configuration changed on disk; restart to validate and load it before editing domains`.

**Controller hostname as a route.** `RESERVED_ROUTE: Controller hostname is reserved`.

**Overlapping routes.** `ROUTE_CONFLICT` names the app that already owns the route.

**Certificates need DNS first.** HTTPS issuance needs the hostname to resolve to the server and ports 80/443 open.

## Advanced

- To serve some apps only to a VPN or VPC with your own certificates, see [Private domains](private-domains.md).
- When reusing an existing Nginx (`nginx-existing`), Hostlier manages only its own routes. See [Install on your server](install.md#nginx-existing-retries).
- On a fleet, relayed apps (`ingress.mode: relay`) have their domains checked on the master. See [Swarms](swarms.md).

## Related

- [Deploy and update](deploy.md)
- [Private domains](private-domains.md)
- [Traffic policies](traffic-policies.md)
