---
name: hostlier-invites
description: List, invite and revoke visitors of Hostlier apps deployed with access.mode invite.
---

# Hostlier invites

Apps whose `.hostlier` sets `access: {mode: invite}` are reachable only by invited email addresses. Visitors sign in with a code emailed by the controller, so the controller needs email delivery configured; invite-only deploys are refused otherwise.

- `hostlier invites list APP` shows invited addresses.
- `hostlier invites invite APP EMAIL` adds an address immediately, without a redeploy. Add `--link` to also get a single-use sign-in link (valid 7 days) to send to that person; opening it still requires the emailed code.
- `hostlier invites revoke APP EMAIL` removes access at once, including existing sessions and unused links. A revoked address stays revoked even if the app's YAML `invites` list still names it; invite it again to restore access.

The same commands are available as `hostlier access invites ...`. Inviting and revoking change who can reach an app, so they go through the usual owner approval. Only invite or revoke the exact addresses the user named.
