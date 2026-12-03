# Private domains: VPN/VPC-only apps

[All guides](../../GUIDE.md) · [Domains and routes](domains.md) · [Named endpoints](endpoints.md)

A private domain serves apps only to your own networks: a VPN, a VPC, Tailscale, WireGuard, or an office range. The rest of the controller is unchanged, so one controller can serve public apps and internal apps side by side.

Each private domain sets two things:

- **Who may connect**: client networks (CIDRs) allowed to reach routes under the domain. Everyone else gets `403`.
- **Where certificates come from**: your files, a Hostlier-owned private CA, your own intermediate CA, or your private ACME server (Vault PKI, step-ca). Private hostnames are never sent to a public CA.

## Configure the server

Private settings live in `/etc/hostlier/config.yaml` next to the domain list. Restart `hostlier.service` after editing.

```yaml
version: 1
domains:
  - apps.example.com          # public, automatic HTTPS as before
  - corp.internal             # private
private:
  corp.internal:
    allow: [10.0.0.0/8, 100.64.0.0/10]
    tls:
      mode: files
      certificate: /etc/hostlier/tls/corp.internal/fullchain.pem
      key: /etc/hostlier/tls/corp.internal/privkey.pem
      ca: /etc/hostlier/tls/corp.internal/root.pem
```

- Every key under `private` must also be listed in `domains`. Subdomains are covered too: `corp.internal` covers `admin.corp.internal` and `a.b.corp.internal`.
- A private domain can sit inside a public one, for example `internal.example.com` under `example.com`. A plain domain inside a private one is rejected, because it would quietly publish part of the private zone.
- `allow` takes CIDRs or single addresses. `0.0.0.0/0` and `::/0` are rejected; use a public domain instead.
- File paths must be absolute. The Caddy service user must be able to read them (for example `root:caddy`, mode `0640`). The controller also reads them to check coverage and detect rotation.

`hostlier domains add` and `hostlier domains remove` keep the `private` section intact. Removing a domain that still has private settings is refused; delete its `private` entry first and restart.

## Certificate modes

| `mode` | You provide | Who renews | Clients trust |
| --- | --- | --- | --- |
| `files` | `certificate` (full chain) and `key`; optional `ca` | You. Hostlier reloads changed files within a minute | Your CA |
| `internal` | nothing | Hostlier (short-lived certificates) | Hostlier's private CA root |
| `ca` | `certificate` and `key` of an **intermediate** CA, plus your root as `ca` | Hostlier signs per-host certificates with your intermediate | Your existing root |
| `acme` | `directory` URL; optional `ca` and `eab` | Your ACME server (Vault PKI, step-ca, …) | Your existing root |

`ca` names the root that clients trust. Hostlier uses it to verify each deployment before reporting success. With `acme`, it is also the root trusted when connecting to the ACME directory.

### `files` — bring your own certificate

Use a wildcard certificate (or one that lists every hostname) issued by your corporate CA. A wildcard covers exactly one label: `*.corp.internal` covers `admin.corp.internal` but not `a.b.corp.internal`. Deploying a route the certificate does not cover is rejected before anything changes.

Hostlier checks the files every minute and reloads the edge when they change. That makes `files` work with anything that renders certificates to disk: Vault Agent templates, cert-manager exports, or your own renewal job.

### `internal` — Hostlier's private CA

```yaml
private:
  lab.internal:
    allow: [100.64.0.0/10]
    tls:
      mode: internal
```

Hostlier runs a private CA on the edge and issues short-lived certificates automatically. Install its root on the devices that use the apps. On the server, run:

```sh
curl -s http://127.0.0.1:2019/pki/ca/hostlier-private | jq -r .root_certificate > hostlier-private-root.pem
```

The root is never added to the server's own trust store.

### `ca` — your intermediate signs

```yaml
private:
  corp.internal:
    allow: [10.0.0.0/8]
    tls:
      mode: ca
      certificate: /etc/hostlier/tls/corp/intermediate.pem
      key: /etc/hostlier/tls/corp/intermediate.key
      ca: /etc/hostlier/tls/corp/root.pem
```

Certificates chain to your existing root, so clients need no new trust. This mode puts an intermediate CA private key on the server. Many security teams won't allow that; if yours won't, use `acme`. The root's private key is never needed.

### `acme` — Vault PKI, step-ca or another private ACME server

```yaml
private:
  corp.internal:
    allow: [10.0.0.0/8]
    tls:
      mode: acme
      directory: https://vault.corp.internal:8200/v1/pki_int/acme/directory
      ca: /etc/hostlier/tls/corp/root.pem
      eab:                       # only if your ACME server requires it
        keyId: 0bd5b2a1-…
        macKeyFile: /etc/hostlier/tls/corp/eab.key
```

This is the recommended mode when your CA lives in Vault. Vault's PKI engine supports ACME from 1.14. Enable it on the mount, and Hostlier then requests per-host certificates the same way it uses Let's Encrypt for public domains:

- No CA key and no long-lived Vault token are stored on the server.
- Each certificate key is generated on the server; only signing requests go to Vault.
- Vault's roles, policies and audit log decide what may be issued.

Make sure that:

- The edge can reach `directory` over HTTPS. If the server uses an outbound proxy, add the Vault host to `NO_PROXY` for the Caddy service.
- The ACME server can reach the edge on port 80 or 443 over the private network to validate challenges. Challenge traffic is handled before the network allowlist, so `allow` does not need to include the ACME server.
- The EAB MAC key stays in its own file. Caddy reads it when it starts issuing, so it is never copied into Caddy's saved configuration.

## Deploy an internal app

Mark the listener `exposure: internal` and give it a route under a private domain:

```yaml
version: 2
name: admin
source:
  image: ghcr.io/acme/admin:1.4
endpoint:
  exposure: internal
  port: 8080
  route: https://admin.corp.internal
health:
  path: /health
```

Planning enforces the pairing in both directions:

- `exposure: internal` on a public domain fails with `ROUTE_NOT_PRIVATE`.
- `exposure: public` on a private domain fails with `ROUTE_PRIVATE`.

Named endpoints can mix exposures. For example, a public API and an internal admin listener can live in one app. Internal listeners support the same protocols, streaming, WebSockets and [traffic policies](traffic-policies.md) as public ones.

Readiness checks for private routes go through the server's own edge over loopback, using the domain's root. So deployments don't need the private hostname to resolve on the server itself, or any internet reachability.

## How enforcement works

- Private and public routes share the edge's HTTPS listener. Each private route first checks the client address against `allow`. Loopback is always allowed so the controller can run readiness checks.
- Run the edge where client addresses are real. Behind a NAT or load balancer that rewrites source addresses, the allowlist sees the balancer's address.
- An `internal` listener whose domain is no longer private refuses every non-loopback client. It is never published as public.
- Hostnames under a `files` domain are excluded from automatic certificate management, so they never fall back to a public CA:
  - A missing or unreadable file stops the edge update with `PRIVATE_TLS`, and the previous configuration keeps serving.
  - An expired certificate is served as-is until you replace it.
- Private DNS is up to you. Point the private names at the server's VPN/VPC address in your private zone, split-horizon DNS, or MagicDNS.

## Reaching a private controller

If the controller's own hostname is under a private domain, it uses that domain's certificate. It is **not** network-gated, so you can still reach it to recover access. Point the CLI at your root with `HOSTLIER_CA_FILE=/path/to/root.pem`.

## Current limits

- Private domains need Hostlier's Caddy edge. The controller refuses to start with private domains on `nginx`, `nginx-existing` or `nginx-gateway`.
- Private settings are edited in `/etc/hostlier/config.yaml` and applied on restart. There is no CLI for them yet.
- Workflow API routes (`kind: workflow` with `api.route`), functions (`kind: function`), and tunnel domains (`--tunnel-domain`) are public-only and cannot overlap a private domain.
- Controllers older than this release reject a configuration containing `private`. Remove the section before downgrading.
