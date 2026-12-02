#!/usr/bin/env bash
# Run the journaled same-server cutover and call the site's provisioner for external workloads.
set -euo pipefail
umask 077

usage() {
    cat <<'EOF'
Usage: hostlier-cutover.sh plan|apply|status --work-dir DIR [--site-hook EXECUTABLE] [--disable-swap]

Run as root on the Hostlier server. DIR is an existing private backup directory.
Use the same DIR to resume an interrupted cutover. plan and status are read-only.
plan and apply require a site hook. apply requires an interactive terminal.
EOF
}

die() {
    printf 'Cutover: %s\n' "$*" >&2
    exit 1
}

# The work directory holds customer credentials. The site hook executes as root.
validate_paths() {
    python3 - "$work" "${site_hook:-}" <<'PY'
import os
from pathlib import Path
import stat
import sys

for value, private in ((sys.argv[1], True), (sys.argv[2], False)):
    if not value:
        continue
    path = Path(value)
    try:
        if not path.is_absolute() or str(path.resolve(strict=True)) != value:
            raise ValueError("use an absolute, canonical path")
        info = path.stat()
        if private and (not stat.S_ISDIR(info.st_mode) or info.st_mode & 0o077):
            raise ValueError("work directory must be private (0700)")
        if not private and (not stat.S_ISREG(info.st_mode) or not os.access(path, os.X_OK)):
            raise ValueError("site hook must be an executable file")
        for part in (path, *path.parents):
            info = part.stat()
            if info.st_uid != 0 or info.st_mode & 0o022:
                raise ValueError("path and parents must be owned by root and protected from writes")
    except (OSError, RuntimeError, ValueError) as exc:
        sys.exit(f"Cutover: {value}: {exc}")
PY
}

exists() {
    [[ -e "$1" || -L "$1" ]]
}

# Inspect native results without relaying credential-bearing site logs to the terminal.
review_plan() {
    python3 -c '
import json
import re
import sys

mode, allow_swap = sys.argv[1:]
plan = json.load(sys.stdin)
errors = plan["errors"]
if not isinstance(errors, list) or not all(isinstance(item, str) for item in errors):
    sys.exit("Cutover: invalid native plan.")
if mode == "fingerprint":
    fingerprint = plan.get("fingerprint", "")
    if not errors and re.fullmatch(r"[a-f0-9]{64}", fingerprint):
        print(fingerprint)
        sys.exit(0)

expected = {
    "Existing Kubernetes assets cannot be adopted by migration: /usr/local/bin/k3s",
    "Existing Kubernetes assets cannot be adopted by migration: /var/lib/rancher/k3s",
    "Existing Kubernetes assets cannot be adopted by migration: /etc/systemd/system/k3s.service",
    "Existing external k3s configuration requires explicit review: /etc/rancher/k3s/config.yaml",
}
blocked = False
for error in errors:
    pending = mode == "initial" and (
        error in expected
        or allow_swap == "1" and error.startswith("Disable host swap before migration;")
    )
    print(("Expected before preparation: " if pending else "BLOCKED: ") + error, file=sys.stderr)
    blocked |= not pending

if mode == "fingerprint":
    sys.exit(1)
apps = plan.get("applications", [])
volumes = plan.get("volumes") or []
print(f"Hostlier applications: {len(apps)}. Persistent volumes: {len(volumes)}.")
print("Applications: " + ", ".join(apps))
sys.exit(int(blocked))
' "$1" "$disable_swap"
}

runtime_migration() {
    "$controller" migrate "$@" --state-dir "$state_dir" --config "$config" 9<&-
}

preparation() {
    "$controller" migrate prepare "$@" --state-dir "$state_dir" --backup-dir "$work/preparation" 9<&-
}

# Require a completed native journal belonging to this cutover before skipping any action.
completed_journal() {
    python3 -c '
import json
import sys

journal = json.load(sys.stdin)
kind, backup = sys.argv[1:]
details = journal.get("plan", {}) if kind == "preparation" else journal
if details.get("backupDirectory") != backup:
    sys.exit("Cutover: existing journal belongs to a different backup directory.")
phase = journal.get("phase", "unknown")
if phase != "completed":
    sys.exit(f"Cutover: {kind} journal is {phase}; use native status and recovery.")
' "$1" "$work/$1"
}

call_site() {
    local stage="$1" log
    if [[ "$stage" == check ]]; then
        "$site_hook" "$stage" "$work" >/dev/null 2>&1 9<&- ||
            die 'Site check failed. Inspect the site hook and its inputs before continuing.'
        return
    fi
    log=$(mktemp "$work/$stage.log.XXXXXXXX")
    printf 'Running site %s. Private log: %s\n' "$stage" "$log"
    "$site_hook" "$stage" "$work" >"$log" 2>&1 9<&- ||
        die "Site $stage failed. Review $log and rerun apply with the same work directory."
}

site_once() {
    local stage="$1"
    if [[ ! -d "$work/$stage.done" ]]; then
        call_site "$stage"
        mkdir -- "$work/$stage.done"
    fi
}

approve_cutover() {
    local answer
    [[ -t 0 ]] || die 'Apply requires an interactive terminal.'
    printf 'Back up the site and start the reviewed cutover? Type yes to proceed: ' >&2
    read -r answer && [[ "$answer" == yes ]] || die 'Cancelled.'
}

# An active old cluster makes the initial migration preview incomplete by design.
initial_plan() {
    local stage=initial
    if exists "$work/preparation"; then
        stage=ready
    fi
    runtime_migration plan --to k3s --backup-dir "$work/runtime" --json | review_plan "$stage"
}

show_status() {
    local stage
    if exists "$work/preparation"; then
        preparation status
    else
        printf 'Host preparation has no journal.\n'
    fi
    if exists "$state_dir/migration.json"; then
        runtime_migration status
    else
        printf 'Runtime migration has no journal.\n'
    fi
    for stage in snapshot quiesce restore; do
        if [[ -d "$work/$stage.done" ]]; then
            printf 'Site %s completed.\n' "$stage"
        fi
    done
}

prepare_host() {
    local fingerprint
    local -a actions=(--quarantine-k3s)
    if [[ "$disable_swap" == 1 ]]; then
        actions+=(--disable-swap)
    fi
    fingerprint=$(preparation plan "${actions[@]}" | review_plan fingerprint)
    # The native command prints and enforces this exact plan before asking for approval.
    preparation apply "${actions[@]}" --fingerprint "$fingerprint"
    preparation status | completed_journal preparation
}

restore_site() {
    [[ -d "$work/snapshot.done" ]] || die 'No completed site snapshot for this run.'
    runtime_migration status | completed_journal runtime
    if ! systemctl is-active --quiet hostlier.service || ! systemctl is-active --quiet k3s.service; then
        die 'Hostlier and K3s must be active before restoring site workloads.'
    fi
    site_once restore
    call_site verify
    printf 'Migration and site verification completed. Backups retained at %s.\n' "$work"
}

apply_cutover() {
    # Lock the controller state directory so a different backup directory cannot run a second cutover.
    exec 9<"$state_dir"
    flock -n 9 || die 'Another cutover is using this controller state directory.'
    if exists "$state_dir/migration.json"; then
        restore_site
        return
    fi
    if exists "$work/runtime"; then
        die 'Runtime backup directory exists without a native journal. Inspect the interrupted attempt first.'
    fi
    if exists "$work/preparation"; then
        [[ -d "$work/snapshot.done" && -d "$work/quiesce.done" ]] ||
            die 'Existing host preparation has no site snapshot or quiesce checkpoint for this run.'
        preparation status | completed_journal preparation
    fi
    initial_plan
    if [[ ! -d "$work/snapshot.done" ]]; then
        call_site check
    fi
    approve_cutover
    site_once snapshot
    site_once quiesce
    if ! exists "$work/preparation"; then
        prepare_host
    fi
    runtime_migration apply --to k3s --backup-dir "$work/runtime"
    restore_site
}

main() {
    local action
    action="${1:-}"
    case "$action" in
        plan|apply|status) shift ;;
        -h|--help) usage; return ;;
        *) usage >&2; exit 2 ;;
    esac
    work=
    site_hook=
    disable_swap=0
    controller=/usr/local/bin/hostlier-controller
    state_dir=/var/lib/hostlier
    config=/etc/hostlier/config.yaml
    while (( $# )); do
        case "$1" in
            --work-dir|--site-hook)
                (( $# >= 2 )) && [[ -n "$2" && "$2" != --* ]] || die "Missing value for $1."
                if [[ "$1" == --work-dir ]]; then work="$2"; else site_hook="$2"; fi
                shift 2 ;;
            --disable-swap) disable_swap=1; shift ;;
            *) die "Unknown option $1." ;;
        esac
    done
    [[ "$OSTYPE" == linux* && "$EUID" == 0 ]] || die 'Run on the Linux Hostlier server as root.'
    export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
    [[ -n "$work" ]] || die 'Pass --work-dir with an existing private backup directory.'
    [[ -x "$controller" ]] || die 'The installed hostlier-controller binary is unavailable.'
    if [[ "$action" != status ]]; then
        [[ -n "$site_hook" ]] || die 'Pass --site-hook for the site backup and restore.'
    fi
    validate_paths
    case "$action" in
        plan) call_site check; initial_plan ;;
        apply)
            [[ -t 0 ]] || die 'Apply requires an interactive terminal.'
            apply_cutover ;;
        status) show_status ;;
    esac
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
    main "$@"
fi
