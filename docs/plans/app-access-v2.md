# App access v2: own email/auth config, and access in front of every workload kind

Status: Part A done except A4 (Fused email app, outside this repo); Part B implemented on `feat/app-access-tokens` except the B9 live checks. Builds on invite-only access (`docs/guides/invite-access.md`, branch `integrate/invite-on-trim`).

## Goals

1. App access has its **own** email and auth configuration, separate from CLI/device email enrollment.
2. Operators can put access in front of **every** reachable workload: web apps, gRPC endpoints, traffic-policy endpoints, functions, workflow APIs and cron HTTP triggers.
3. Nothing changes for apps without `access`; anything unsupported is rejected at deploy, never published open.

## Today

- Codes are sent with the sender from `emailauth` enrollment config, which requires `allowedEmails` (1–100) meant for CLI enrollment.
- Access is cookie + redirect only, which suits browsers but not machine clients (gRPC, function callers, webhooks).
- Config validation rejects `access` on traffic-policy/gRPC endpoints and on cron, function, workflow and memory kinds.
- Functions and workflow APIs already have their own `auth` (`bearer` / `hmac` with a `secret://` reference).

## Part A — separate app-access email/auth config

New controller file `/etc/hostlier/app-access.yaml` (0600, same private-file checks as the enrollment config):

```yaml
email:
  provider: smtp | fused        # same delivery backends as enrollment, configured independently
  from: "Acme Access <access@acme.dev>"
  smtp: {host, port, mode, username, passwordEnv | passwordFile}
  fused: {engineURL, appFamilyID, tokenEnv | tokenFile}
defaults:
  sessionTTL: 168h
  codeTTL: 10m
  codeAttempts: 5
  inviteLinkTTL: 168h
branding:
  productName: "Acme"            # shown on sign-in page and in emails
```

- No `allowedEmails`: who may sign in comes only from each app's invite list.
- Loading: if `app-access.yaml` is absent, fall back to the enrollment sender for one release and log a deprecation warning; then require it. (Decision needed — see below.)
- `ACCESS_EMAIL_UNAVAILABLE` now refers to this file.
- Per-app overrides stay in the app YAML (`access.sessionTTL`, later `access.from`).

Tasks
- [x] A1 `internal/appaccess/config.go`: load and validate `app-access.yaml`; build a `emailauth.Sender` from it without the enrollment allowlist.
- [x] A2 Controller wiring: separate sender and rate-limit budgets for app access vs enrollment; fallback + warning.
- [x] A3 `hostlier-controller app-access test-email --to ADDRESS` sends a test mail.
- [ ] A4 Fused email app: render `purpose: "app-access"` with sign-in wording and `branding.productName`.
- [x] A5 Docs + migration note.

## Part B — access in front of non-browser workloads

### Credential model

Browsers keep the cookie. Machine clients get an **access token**:

- An invited person (or the operator for a service account) issues a token: `hostlier invites token <app> <email> [--ttl 30d] [--name ci]`, or from the signed-in web page.
- Format `hla_<random>`; only its hash is stored, scoped to one app, bound to the invitee email, revocable individually and automatically when the email is revoked.
- Sent as `Authorization: Bearer hla_...` (HTTP) or `authorization` metadata (gRPC).
- The controller check accepts **either** a valid cookie or a valid token; responses never echo the token.

Optional per-app setting:

```yaml
access:
  mode: invite
  clients: [browser, token]      # default: browser for web apps, token for everything else
```

### Edge behavior per kind

| Kind | Unauthenticated response | Notes |
| --- | --- | --- |
| Web app | 302 to sign-in (today) | cookie or token |
| gRPC endpoint | gRPC `UNAUTHENTICATED` (status 16), no redirect | nginx: `auth_request` in the `grpc_pass` location + `error_page 401` that returns trailers `grpc-status: 16`; Caddy: forward-auth subroute returning the same |
| Traffic-policy endpoint | 401 JSON for HTTP routes, gRPC status for gRPC rules | wrap every allowed location; deny locations stay as they are |
| Function / workflow API | 401 | access check runs **before** the existing `auth` (bearer/hmac). Both must pass if both are configured; config warns if `auth: bearer` and `access` are combined without `clients: [token]` |
| Cron HTTP trigger | — | internal trigger path bypasses access (controller-originated); any public route behaves like a function |
| Memory exports | stay rejected | not a public user-facing surface; revisit separately |

Webhooks: providers can't do email sign-in. Keep using function `auth: hmac` for those and don't put `access` on webhook functions (validation error if both `access` and `auth: hmac` are set, since HMAC already authenticates the sender).

Tasks
- [x] B1 Store: `app_access_tokens` table (hash, app, email, name, expiry, last used); revoke-by-email cascades.
- [x] B2 `appaccess`: token issue/verify; check endpoint accepts cookie or bearer; constant-time compare on hashes.
- [x] B3 CLI: `hostlier invites token|tokens|revoke-token|grant-tokens|revoke-tokens`; self-service token page for invitees with token permission; dashboard App access panel.
- [x] B4 Config: allow `access` on gRPC, traffic-policy, function and workflow kinds; add `clients`; the conflict rules above.
- [x] B5 nginx-existing renderer: gRPC locations (`grpc_pass`) and traffic-policy locations get the access check with kind-appropriate error responses.
- [x] B6 Caddy renderer: same for `buildTrafficPolicyRoute` and gRPC routes.
- [x] B7 Functions/workflow API path in the controller: run the access check before `FunctionAuth`.
- [x] B8 Tests: per-kind render tests; check endpoint with cookie/token/neither; gRPC `UNAUTHENTICATED` mapping asserted at render level (real client in B9); byte-identical output for apps without `access`.
- [ ] B9 Live checks on nginx-existing and Caddy: POST body passes through the check; gRPC unary and streaming calls survive `auth_request`/forward-auth; a real gRPC client sees `UNAUTHENTICATED` (status 16) without a token; token revocation is immediate; a scheduled function behind access still fires; workflow API with access + bearer.

## Order

1. Part A (small, unblocks real use).
2. B1–B3 (tokens), then B4 + B7 (functions/workflows, controller-only).
3. B5–B6 (edge: gRPC and traffic-policy), then B8–B9.

## Decisions needed

- Fallback to the enrollment sender when `app-access.yaml` is missing: implemented as a logged fallback; decide when to remove it.
- Decided: operators always issue tokens; invitees mint their own only with a per-invite token permission.
- Decided: default token lifetime 30 days, max 365 days, `never` allowed; all tokens die with the invite or the permission.
- Behavior when access is removed from an app: keep invites (today) or wipe.
