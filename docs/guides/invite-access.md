# Invite-only apps

Lock an app so only people you invite can open it. Visitors sign in with a code
sent to their email; there are no passwords and no public paths.

## Prerequisite: app access email

Invite-only apps send sign-in codes by email. Configure this once per controller in
`/etc/hostlier/app-access.yaml` (owner-only, `chmod 600`). It is separate from CLI
email enrollment and has no allowlist: each app's invite list decides who can sign in.

```yaml
email:
  provider: smtp                 # or fused
  from: "Acme Access <access@acme.dev>"
  smtp:
    host: smtp.acme.dev
    port: "465"
    mode: tls                    # or starttls
    username: access@acme.dev
    passwordFile: smtp-password  # or passwordEnv; relative to this file
# fused: {engineURL, appFamilyID, tokenEnv | tokenFile}
defaults:                        # all optional
  sessionTTL: 168h               # 5m–720h; an app's access.sessionTTL wins
  codeTTL: 10m                   # 1m–1h
  codeAttempts: 5                # 1–10
  inviteLinkTTL: 168h            # 1h–720h
branding:
  productName: Acme              # shown on the sign-in page and in emails
```

Check delivery before deploying:

```sh
sudo hostlier-controller app-access test-email --to you@example.com
```

The controller reads the file at startup (`--app-access-config` or
`HOSTLIER_APP_ACCESS_CONFIG` override the path). If it is missing, the controller
temporarily falls back to the email enrollment sender and logs a warning; that
fallback will be removed. With neither configured, deploying an invite-only app
fails with `ACCESS_EMAIL_UNAVAILABLE`.

## Configure

```yaml
access:
  mode: invite
  invites: [ada@example.com, grace@example.com]
  sessionTTL: 168h   # optional, 5m to 720h, default 168h
  clients: [browser, token]   # optional, see "Who can get through"
```

Without an `access` block (or with `mode: public`) the app is public and its
edge configuration is unchanged. `invites` is a seed list: each deploy adds the
listed addresses, but never re-adds one you revoked from the CLI.

## Manage invites without redeploying

```sh
hostlier invites list web
hostlier invites invite web ada@example.com
hostlier invites invite web ada@example.com --link   # also prints a sign-in link
hostlier invites revoke web ada@example.com
```

The dashboard's **Access & devices** page has the same controls under **App
access** (invites, token permission, tokens). Every change, from the CLI or the
dashboard, needs owner approval like other management requests.

These are also available as `hostlier access invites ...`. Revocation is
immediate: every request re-checks the invite list, so existing sessions and
unused links stop working at once.

## How visitors sign in

1. An unauthenticated request is redirected to `/.hostlier/access/` under the
   app's route.
2. The visitor enters their email and receives a 6-digit code (by default valid 10
   minutes, 5 attempts). Uninvited addresses see the same page but get no email.
3. A correct code sets an HttpOnly, Secure, SameSite=Lax cookie scoped to that
   app and route, valid for `sessionTTL`.

An invite link (`--link`) is single-use, expires after 7 days and identifies the
invite; the visitor still confirms with an emailed code. Only a hash of the link
token is stored.

## Access tokens

Scripts, gRPC clients and other machines cannot do an email sign-in. They send an
access token instead:

```sh
hostlier invites token web ada@example.com --name ci --ttl 90d   # prints hla_... once
hostlier invites token web ada@example.com --ttl never           # does not expire
hostlier invites tokens web                                      # list, no secrets
hostlier invites revoke-token web tok_0123456789abcdef
```

- Lifetime defaults to 30 days, at most 365 days (`--ttl` accepts `12h`, `30d`,
  ...), or `never`.
- Every token is bound to one app and one invited address. Revoking the address
  (`invites revoke`) revokes all of its tokens, including non-expiring ones.
- Only a hash is stored; the secret is shown once and never logged. The list shows
  name, expiry, creation and last use.
- Send it as `Authorization: Bearer hla_...`, or in the `Hostlier-Access-Token`
  header when `Authorization` already belongs to the app (for example a function
  with `auth.mode: bearer`). gRPC clients send `authorization` or
  `hostlier-access-token` metadata.
- The edge removes Hostlier tokens after checking them, so your app never sees
  them: `Hostlier-Access-Token` is always dropped, and `Authorization` is dropped
  only when it carries an `hla_` token. Any other `Authorization` value (such as a
  function's own bearer secret) is passed through unchanged.

### Letting invitees create their own tokens

Operators can always issue tokens. To let an invitee manage personal tokens:

```sh
hostlier invites invite web ada@example.com --tokens   # invite with permission
hostlier invites grant-tokens web ada@example.com
hostlier invites revoke-tokens web ada@example.com      # also deletes their tokens
```

A signed-in invitee with the permission manages tokens at
`<app route>/.hostlier/access/tokens`. Without the permission that page answers
403 and shows nothing. On routes that do not accept browsers, a successful sign-in
lands on that page.

## Who can get through

`access.clients` decides which credentials each routed endpoint accepts:

| Kind | Default clients | Unauthenticated response |
| --- | --- | --- |
| Web app (plain HTTP endpoint) | `browser` | 302 to the sign-in page |
| gRPC endpoint | `token` | gRPC status 16 `UNAUTHENTICATED` (trailers-only, HTTP 200) |
| Traffic-policy endpoint, HTTP rules | `token` | 401 JSON on allowed routes; denied routes keep 403 |
| Traffic-policy endpoint, gRPC rules | `token` | `UNAUTHENTICATED` on allowed methods; denied methods keep status 7 |
| `kind: function` | `token` | 401 JSON |
| `kind: workflow` with `api.route` | `token` | 401 JSON; also checked inside the controller |

`clients: [browser, token]` accepts both; with `browser` included, unauthenticated
requests are redirected to sign in. gRPC endpoints never use `browser`, so
`clients: [browser]` on an app with a gRPC endpoint is rejected.

- The access check runs before a function's or workflow API's own `auth`; when
  both are configured both must pass.
- `access` with `auth.mode: hmac` (or `api.auth.mode: hmac`) is rejected: webhook
  senders cannot sign in and HMAC already authenticates them.
- `access` with `auth.mode: bearer` requires `clients` to include `token`.
- A function's `schedule` keeps working: the controller adds a short-lived
  internal credential that only unlocks the function's own routes and is dropped
  on redirects.
- `kind: cron` and `kind: memory` still reject `access`.

## Notes

- Supported on the Caddy and `nginx-existing` edges. `nginx-existing` needs nginx
  built with `ngx_http_auth_request_module` (standard in most distributions).
- Each routed endpoint of the app has its own sign-in and cookie.
- Sessions survive controller restarts; codes that were sent but not yet used do
  not.
- Edge configuration of apps without `access` is unchanged.
