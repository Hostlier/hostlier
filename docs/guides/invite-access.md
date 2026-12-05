# Invite-only apps

Lock an app so only people you invite can open it. Visitors sign in with a one-time code sent to their email; there are no passwords. Scripts, gRPC clients and other machines use per-person access tokens instead. Use this for staging sites, internal tools and private APIs that must stay on a public domain. For network-level restriction, see [Private domains](private-domains.md).

## Before you start

- A routed endpoint on the Caddy edge or `nginx-existing`. On `nginx-existing`, nginx needs `ngx_http_auth_request_module` (standard in most distributions).
- App access email configured on the controller (below). Without it, deploys fail with `ACCESS_EMAIL_UNAVAILABLE`.
- Every invite or token change needs owner approval ([Approvals, devices and credentials](approvals-and-credentials.md)).

## Quick start

1. Configure email once in `/etc/hostlier/app-access.yaml` (owner-only, `chmod 600`):

   ```yaml
   email:
     provider: smtp
     from: "Acme Access <access@acme.dev>"
     smtp:
       host: smtp.acme.dev
       port: "465"
       mode: tls
       username: access@acme.dev
       passwordFile: smtp-password
   ```

   ```sh
   sudo systemctl restart hostlier
   sudo hostlier-controller app-access test-email --to you@example.com
   ```

2. Add to the app's `.hostlier`:

   ```yaml
   access:
     mode: invite
     invites: [ada@example.com, grace@example.com]
   ```

3. Deploy, then invite more people without redeploying:

   ```sh
   hostlier deploy
   hostlier invites invite web linus@example.com --link
   ```

## How it works

**Signing in.**

1. An unauthenticated browser request is redirected to `/.hostlier/access/` under the app's route.
2. The visitor enters an email and receives a 6-digit code (default 10 minutes, 5 attempts). Uninvited addresses see the same page but get no email.
3. A correct code sets an HttpOnly, Secure, SameSite=Lax cookie scoped to that app and route, valid for `sessionTTL`.

An invite link (`--link`) is single-use, valid for 7 days by default, and identifies the invite; the visitor still confirms with an emailed code. Only a hash of the link token is stored.

**Invites.** `access.invites` is a seed list: each deploy adds listed addresses but never re-adds one you revoked from the CLI. Every request re-checks the invite list, so revocation is immediate for sessions, links and tokens.

**Access tokens.** Tokens start with `hla_`, are bound to one app and one invited address, and are shown once. Only a hash is stored. Send one as:

- `Authorization: Bearer hla_...`, or
- `Hostlier-Access-Token: hla_...` when the app owns `Authorization` (for example a function with `auth.mode: bearer`).
- gRPC clients send `authorization` or `hostlier-access-token` metadata.

The edge strips Hostlier tokens after checking them: `Hostlier-Access-Token` is always dropped, and `Authorization` is dropped only when it carries an `hla_` token. Any other `Authorization` value passes through unchanged.

**Who can get through.** `access.clients` sets which credentials each routed endpoint accepts:

| Kind | Default clients | Unauthenticated response |
| --- | --- | --- |
| Web app (plain HTTP endpoint) | `browser` | 302 to the sign-in page |
| gRPC endpoint | `token` | gRPC status 16 `UNAUTHENTICATED` (trailers-only, HTTP 200) |
| Traffic-policy endpoint, HTTP rules | `token` | 401 JSON on allowed routes; denied routes keep 403 |
| Traffic-policy endpoint, gRPC rules | `token` | `UNAUTHENTICATED` on allowed methods; denied methods keep status 7 |
| `kind: function` | `token` | 401 JSON |
| `kind: workflow` with `api.route` | `token` | 401 JSON; also checked inside the controller |

With `browser` included, unauthenticated requests redirect to sign in. Each routed endpoint has its own sign-in and cookie.

The access check runs before a function's or workflow API's own `auth`; when both are configured, both must pass. A function `schedule` keeps working: the controller adds a short-lived internal credential that only unlocks the function's own routes.

Sessions survive controller restarts; unused codes do not. Apps without `access` keep their edge configuration unchanged.

## Properties

### `access` (app manifest)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `mode` | string | `public` | `invite`, `public` | `invite` turns on sign-in. |
| `invites` | list of emails | `[]` | at most 500 valid addresses | Seed invite list. |
| `sessionTTL` | duration | controller default (`168h`) | `5m`–`720h` | Browser session lifetime. |
| `clients` | list | per kind (table above) | `browser`, `token`, or both; not empty | Accepted credentials. |

`invites`, `sessionTTL` and `clients` require `mode: invite`.

### `/etc/hostlier/app-access.yaml` (controller)

| Property | Type | Default | Allowed values / limits | Description |
| --- | --- | --- | --- | --- |
| `email.provider` (required) | string | — | `smtp`, `resend`, `plunk` | Sender. `resend` and `plunk` are delivered through Fused and need `email.fused`; anything else fails with "choose resend, plunk or smtp". |
| `email.from` | string | — | address with optional name | From header. |
| `email.smtp.host`, `port` | string | — | — | SMTP server. |
| `email.smtp.mode` | string | — | `tls`, `starttls` | Transport security. |
| `email.smtp.username` | string | — | — | SMTP login. |
| `email.smtp.passwordFile` / `passwordEnv` | string | — | file relative to this file, or env var | SMTP password. |
| `email.fused` | object | — | `engineURL`, `appFamilyID`, `tokenEnv` or `tokenFile` | Fused connection used by the `resend` and `plunk` providers. |
| `defaults.sessionTTL` | duration | `168h` | `5m`–`720h` | Default session; an app's `access.sessionTTL` wins. |
| `defaults.codeTTL` | duration | `10m` | `1m`–`1h` | Code lifetime. |
| `defaults.codeAttempts` | integer | `5` | 1–10 | Wrong code attempts allowed. |
| `defaults.inviteLinkTTL` | duration | `168h` | `1h`–`720h` | Invite link lifetime. |
| `branding.productName` | string | — | at most 64 characters, no line breaks or `<>` | Shown on the sign-in page and in emails. |

The file is at most 64 KiB and is read at startup. `--app-access-config` or `HOSTLIER_APP_ACCESS_CONFIG` override the path. It is separate from CLI email enrollment and has no allowlist: each app's invite list decides who may sign in.

### Access tokens

| Property | Default | Limits |
| --- | --- | --- |
| lifetime (`--ttl`) | `30d` | `1h`–`365d`, or `never` |
| name (`--name`) | — | at most 64 bytes |

## Commands

All are also available as `hostlier access invites ...`. The dashboard's **Access & devices → App access** page has the same controls.

| Command | Description |
| --- | --- |
| `invites list APP` | Invites, token permission and status. |
| `invites invite APP EMAIL [--link] [--tokens]` | Invite. `--link` prints a single-use sign-in link. `--tokens` lets the invitee create personal tokens. |
| `invites revoke APP EMAIL` | Revoke the address and all its tokens, including `never` tokens. |
| `invites grant-tokens APP EMAIL` | Allow the invitee to manage personal tokens. |
| `invites revoke-tokens APP EMAIL` | Withdraw that permission and delete their tokens. |
| `invites token APP EMAIL [--ttl 30d\|never] [--name NAME]` | Issue a token and print it once. |
| `invites tokens APP` | List tokens: name, expiry, creation, last use. No secrets. |
| `invites revoke-token APP TOKEN_ID` | Revoke one token. |

Invitees with token permission manage tokens at `<app route>/.hostlier/access/tokens`. Without permission that page returns 403. On endpoints that don't accept browsers, a successful sign-in lands on that page.

`sudo hostlier-controller app-access test-email --to ADDRESS` checks delivery on the server.

## Common pitfalls

**`ACCESS_EMAIL_UNAVAILABLE` on deploy.** No sender is configured. If `app-access.yaml` is missing, the controller temporarily falls back to the email enrollment sender and logs a warning; that fallback will be removed. Configure the file.

**Controller won't start after editing the file.** Any invalid value is a startup error, never a silent default (for example "defaults.codeTTL must be a duration between 1m0s and 1h0m0s"). Fix the field and restart.

**`clients: [browser]` with a gRPC endpoint.** `INVALID_CONFIG` "access.clients must include token for gRPC endpoints".

**HMAC webhooks.** `access` with `auth.mode: hmac` or `api.auth.mode: hmac` is rejected: webhook senders cannot sign in.

**Bearer functions.** `access` with `auth.mode: bearer` requires `clients` to include `token`. Send the Hostlier token in `Hostlier-Access-Token` so `Authorization` stays free for the function's secret.

**Unsupported kinds.** `kind: cron` and `kind: memory` reject `access` ("access is not supported on kind: …"). `kind: workflow` needs `api.route`. Apps with no routed endpoint fail with "access.mode: invite requires a routed endpoint".

**Settings without `mode: invite`.** "access.invites, access.sessionTTL and access.clients require access.mode: invite".

**Revoked addresses don't come back on deploy.** Removing and re-adding an address in YAML does nothing after a CLI revoke. Run `invites invite` again.

**nginx without `auth_request`.** On `nginx-existing`, the edge check depends on `ngx_http_auth_request_module`. Build or install nginx with it.

## Related

- [Domains and routes](domains.md)
- [Named endpoints and managed files](endpoints.md)
- [Functions](functions.md)
- [Traffic policies](traffic-policies.md)
- [Private domains](private-domains.md)
