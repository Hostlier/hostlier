# Private domains (VPN/VPC only)

A private domain serves apps only to your own networks: a VPN, a VPC, Tailscale, WireGuard or an office range. Clients outside the allowed networks get `403`, and certificates come from your own CA, never a public one. One controller can serve public and private apps side by side. Use it for admin panels and internal tools that should not be reachable from the internet at all.

## Before you start

- The Caddy edge. With private domains configured on `nginx-existing`, the controller refuses to start with `PRIVATE_DOMAIN_EDGE`.
- Root access to the server: private settings live in `/etc/hostlier/config.yaml` and there is no CLI for them.
- Private DNS that points the private names at the server's VPN/VPC address.
- A `version: 2` app with an endpoint ([Named endpoints](endpoints.md)).

## Quick start

1. Edit `/etc/hostlier/config.yaml`:

   ```yaml
   version: 1
   domains:
     - apps.example.com          # public
     - lab.internal              # private
   private:
     lab.internal:
       allow: [100.64.0.0/10]
       tls:
         mode: internal
   ```

2. Restart: `sudo systemctl restart hostlier`.

3. Deploy an internal app:

   ```yaml
   version: 2
   name: admin
   source:
     image: ghcr.io/acme/admin:1.4
   endpoint:
     exposure: internal
     port: 8080
     route: https://admin.lab.internal
   health:
     path: /health
   ```

4. Install the Hostlier private CA root on client devices. On the server:

   ```sh
   curl -s http://127.0.0.1:2019/pki/ca/hostlier-private | jq -r .root_certificate > hostlier-private-root.pem
   ```

## How it works

- Every key under `private` must also be in `domains`. Subdomains are covered: `corp.internal` covers `admin.corp.internal` and `a.b.corp.internal`.
- A private domain may sit inside a public one (`internal.example.com` under `example.com`). A plain domain inside a private one is rejected, because it would publish part of the private zone.
- Private and public routes share the edge's HTTPS listener. Each private route checks the client address against `allow` first. Loopback is always allowed so the controller can run readiness checks.
- Planning enforces the pairing both ways: `exposure: internal` must use a private domain, and a route under a private domain must be `exposure: internal`.
- Named endpoints can mix exposures, for example a public API and an internal admin listener in one app. Internal listeners support the same protocols, streaming, WebSockets and [traffic policies](traffic-policies.md) as public ones.
- Readiness checks go through the server's own edge over loopback using the domain's root. The private hostname doesn't need to resolve on the server, and no internet access is needed.
- An `internal` listener whose domain is no longer private refuses every non-loopback client. It is never published as public.
- `hostlier domains add` and `hostlier domains remove` keep the `private` section intact.

### Certificate modes

| `mode` | You provide | Who renews | Clients trust |
| --- | --- | --- | --- |
| `files` | `certificate` (full chain) and `key`; optional `ca` | You. Changed files are reloaded within a minute | Your CA |
| `internal` | nothing | Hostlier (short-lived certificates) | Hostlier's private CA root |
| `ca` | `certificate` and `key` of an **intermediate** CA, and `ca` (your root) | Hostlier signs per-host certificates | Your existing root |
| `acme` | `directory` URL; optional `ca` and `eab` | Your ACME server (Vault PKI, step-ca, …) | Your existing root |

`ca` names the root clients trust. Hostlier uses it to verify each deployment before reporting success; with `acme` it is also trusted when connecting to the directory.

- **`files`**: use a wildcard certificate or one listing every hostname. A wildcard covers exactly one label: `*.corp.internal` covers `admin.corp.internal`, not `a.b.corp.internal`. Hostnames are excluded from automatic certificate management, so they never fall back to a public CA. Works with anything that writes certificates to disk (Vault Agent, cert-manager exports, your own job).
- **`internal`**: Hostlier runs a private CA on the edge. Its root is never added to the server's own trust store.
- **`ca`**: certificates chain to your root, so clients need no new trust. This puts an intermediate CA private key on the server; if your security team won't allow that, use `acme`.
- **`acme`**: recommended with Vault (PKI ACME from 1.14). No CA key or long-lived Vault token is stored; keys are generated on the server and only signing requests go to the ACME server. Challenge traffic is handled before the network allowlist, so `allow` doesn't need to include the ACME server.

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

## Properties

### `private.<domain>` (server `config.yaml`)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| key | domain | — | must also be in `domains`; no duplicates | The private zone, including subdomains. |
| `allow` (required) | list | — | 1–64 CIDRs or single IPs; not `0.0.0.0/0` or `::/0` | Client networks allowed. |
| `tls.mode` (required) | string | — | `files`, `internal`, `ca`, `acme` | Certificate source. |
| `tls.certificate` | path | — | required for `files`, `ca`; not allowed for `internal`, `acme` | Full chain (`files`) or intermediate (`ca`). |
| `tls.key` | path | — | required for `files`, `ca`; not allowed for `internal`, `acme` | Matching private key. |
| `tls.ca` | path | — | required for `ca`; optional for `files`, `acme`; not allowed for `internal` | Root clients trust. |
| `tls.directory` | URL | — | required for `acme` only; `https`, no credentials, query or fragment | ACME directory. |
| `tls.eab.keyId` | string | — | `acme` only; 1–256 chars, no spaces or `{}` | External account binding key ID. |
| `tls.eab.macKeyFile` | path | — | `acme` only; required with `keyId` | File holding the EAB MAC key. |

Paths must be clean, absolute, at most 1,024 characters, and free of `{}` and control characters. The Caddy service user must be able to read them (for example `root:caddy`, mode `0640`). Fields that don't belong to the chosen mode are rejected rather than ignored.

### App endpoint

| Property | Value for private apps |
| --- | --- |
| `endpoint.exposure` / `endpoints.<name>.exposure` | `internal` |
| `route` | `https://` host under a private domain |

## Common pitfalls

**`ROUTE_NOT_PRIVATE`.** "Internal route … must use a private domain". Add the domain under `private` and restart, or use `exposure: public`.

**`ROUTE_PRIVATE`.** "Route … is under private domain …; set exposure: internal".

**`PRIVATE_TLS`.** The certificate file is missing, unreadable, not PEM, or "does not cover" the hostname. Deploys are rejected before any change; during an edge update the previous configuration keeps serving. Check permissions for the Caddy user and wildcard depth.

**Expired `files` certificates are served as-is.** Hostlier doesn't renew them. Monitor expiry yourself.

**`HTTPS_NOT_READY` on private routes.** The edge could not verify the route with the configured root. Check `tls.ca` matches the issuing chain.

**Allowlist sees the wrong address.** Behind NAT or a load balancer that rewrites source addresses, `allow` sees the balancer. Run the edge where client addresses are real.

**`allows every address`.** `0.0.0.0/0` and `::/0` are rejected; use a public domain.

**Removing a private domain.** `hostlier domains remove` fails with `DOMAIN_PRIVATE` while the domain still has private settings. Delete its `private` entry, restart, then remove.

**Public-only features.** Workflow API routes (`kind: workflow` with `api.route`) and tunnel domains (`--tunnel-domain`) cannot use or overlap a private domain ("Tunnel domain must not overlap private domain …").

**ACME behind a proxy.** If the server uses an outbound proxy, add the ACME host to `NO_PROXY` for the Caddy service. The ACME server must reach the edge on port 80 or 443 over the private network.

**Downgrading.** Controllers older than private-domain support reject a configuration containing `private`. Remove the section before downgrading.

## Advanced

### A controller on a private hostname

If the controller's own hostname is under a private domain, it uses that domain's certificate but is **not** network-gated, so you can still reach it to recover access. Point the CLI at your root with `HOSTLIER_CA_FILE=/path/to/root.pem`.

### Certificate rotation with `files`

Hostlier checks `files` certificates every minute and reloads the edge when they change. The EAB MAC key for `acme` stays in its own file and is never copied into Caddy's saved configuration.

## Related

- [Domains and routes](domains.md)
- [Named endpoints and managed files](endpoints.md)
- [Traffic policies](traffic-policies.md)
- [Invite-only apps](invite-access.md)
