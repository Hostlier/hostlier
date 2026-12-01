---
name: hostlier-token
description: Issue scoped Hostlier API keys and multi-device CLI credentials in one owner-approved step.
---

# Hostlier token

Use `hostlier access token presets` to list named permission presets (`read-only`, `app-deployer`, `fused-deployer`, `swarm-operator`, `sandbox-agent`, `fleet-admin`) and fine-grained capabilities.

Use `hostlier access token create --name NAME --preset PRESET [--app APP[,APP] | --swarm SWARM | --app-prefix PREFIX- --max-apps N] [--for 30d | --no-expiry] [--max-uses 100 | --unlimited] [--output PRIVATE_FILE]` to create a signed `device-v1:` credential and bound authorization grant in one owner-approved request.

For SDKs, pass `--output PRIVATE_FILE` to write `{controllerUrl, credential, clientId}` atomically with `0600` permissions. For another device or coding agent CLI, pipe the issued JSON directly into `hostlier connect https://CONTROLLER --name PROFILE --credential-stdin`. Revoke credentials at any time with `hostlier access clients revoke ID` or `hostlier access authorizations revoke ID`.
