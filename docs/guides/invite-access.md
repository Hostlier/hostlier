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

## Notes

- Supported on the Caddy, `nginx` and `nginx-existing` edges. `nginx-existing`
  needs nginx built with `ngx_http_auth_request_module` (standard in most
  distributions).
- Not supported on endpoints with traffic policies or gRPC, or on cron,
  function, workflow and memory kinds.
- Each routed endpoint of the app has its own sign-in and cookie.
- Sessions survive controller restarts; codes that were sent but not yet used do
  not.
