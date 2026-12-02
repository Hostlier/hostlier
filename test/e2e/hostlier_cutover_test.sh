#!/usr/bin/env bash
# Exercise orchestration against fake native commands without a live cluster or root.
set -euo pipefail
cd -- "$(dirname -- "$0")/../.."
source scripts/hostlier-cutover.sh

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
site_hook="$scratch/site"
cat >"$site_hook" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "site $1" >>"$2/calls"
if [[ "${FAIL_SITE:-}" == "$1" ]]; then
    printf 'protected detail\n'
    exit 1
fi
EOF
chmod +x "$site_hook"

die_test() {
    printf 'Cutover test failed: %s\n' "$*" >&2
    cat "$output" "$work/calls" >&2
    exit 1
}

fixture() {
    work="$scratch/$1"
    state_dir="$work/state"
    output="$work/output"
    mkdir -p "$state_dir"
    touch "$work/calls" "$output"
    disable_swap=0
    fail_prep=0
    fail_runtime=0
    inactive_service=
    plan_error=
    export FAIL_SITE=
}

record() { printf '%s\n' "$*" >>"$work/calls"; }
flock() { :; }
approve_cutover() { record approval; }

systemctl() {
    record "is-active $3"
    [[ "$3" != "$inactive_service" ]]
}

runtime_migration() {
    record "runtime $1"
    case "$1" in
        plan)
            printf '{"applications":["margin-central"],"volumes":[{}],"errors":%s}\n' "${plan_error:-[]}"
            ;;
        apply)
            mkdir -p "$work/runtime"
            if [[ "$fail_runtime" == 1 ]]; then
                printf '{"phase":"restoring","backupDirectory":"%s/runtime"}\n' "$work" >"$state_dir/migration.json"
                return 1
            fi
            printf '{"phase":"completed","backupDirectory":"%s/runtime"}\n' "$work" >"$state_dir/migration.json"
            ;;
        status) cat "$state_dir/migration.json" ;;
    esac
}

preparation() {
    record "preparation $1"
    case "$1" in
        plan)
            printf '{"errors":[],"fingerprint":"%064x"}\n' 1
            ;;
        apply)
            [[ "${*: -2}" == "--fingerprint $(printf '%064x' 1)" ]] || return 2
            mkdir -p "$work/preparation"
            if [[ "$fail_prep" == 1 ]]; then
                printf '{"phase":"quarantining","plan":{"backupDirectory":"%s/preparation"}}\n' "$work" >"$work/preparation/journal"
                return 1
            fi
            printf '{"phase":"completed","plan":{"backupDirectory":"%s/preparation"}}\n' "$work" >"$work/preparation/journal"
            ;;
        status) cat "$work/preparation/journal" ;;
    esac
}

expect_exit() {
    local expected="$1" actual
    shift
    # Disable errexit only in the parent. The child retains production failure semantics.
    set +e
    (set -e; "$@") >"$output" 2>&1
    actual=$?
    set -e
    [[ "$actual" == "$expected" ]] || die_test "expected exit $expected, got $actual"
}

assert_count() {
    local text="$1" expected="$2" found
    found=$(awk -v wanted="$text" '$0 == wanted { count++ } END { print count+0 }' "$work/calls")
    [[ "$found" == "$expected" ]] || die_test "expected $expected occurrences of $text, got $found"
}

preview() {
    call_site check
    initial_plan
}

fixture preview
plan_error='["Existing Kubernetes assets cannot be adopted by migration: /usr/local/bin/k3s"]'
expect_exit 0 preview
[[ "$(cat "$work/calls")" == $'site check\nruntime plan' ]] || die_test 'preview performed additional actions'

fixture normal
expect_exit 0 apply_cutover
expected=$'runtime plan\nsite check\napproval\nsite snapshot\nsite quiesce\npreparation plan\npreparation apply\npreparation status\nruntime apply\nruntime status\nis-active hostlier.service\nis-active k3s.service\nsite restore\nsite verify'
[[ "$(cat "$work/calls")" == "$expected" ]] || die_test 'unexpected cutover ordering'
expect_exit 0 apply_cutover
assert_count 'site quiesce' 1
assert_count 'runtime apply' 1
assert_count 'site restore' 1
assert_count 'site verify' 2

fixture blocker
plan_error='["Fleet controllers and agents require a separate host migration"]'
expect_exit 1 apply_cutover
assert_count 'site snapshot' 0
assert_count 'site quiesce' 0

fixture snapshot_failure
export FAIL_SITE=snapshot
expect_exit 1 apply_cutover
assert_count 'site quiesce' 0
assert_count 'preparation apply' 0
if grep -q 'protected detail' "$output"; then die_test 'site hook output escaped its private log'; fi

fixture preparation_failure
fail_prep=1
expect_exit 1 apply_cutover
assert_count 'runtime apply' 0
fail_prep=0
expect_exit 1 apply_cutover
assert_count 'preparation apply' 1
assert_count 'site quiesce' 1

fixture runtime_failure
fail_runtime=1
expect_exit 1 apply_cutover
assert_count 'site restore' 0
fail_runtime=0
expect_exit 1 apply_cutover
assert_count 'runtime apply' 1
assert_count 'site quiesce' 1
assert_count 'site restore' 0

fixture wrong_workspace
mkdir -p "$work/snapshot.done"
printf '{"phase":"completed","backupDirectory":"/elsewhere"}\n' >"$state_dir/migration.json"
expect_exit 1 apply_cutover
assert_count 'site restore' 0

fixture inactive_k3s
inactive_service=k3s.service
expect_exit 1 apply_cutover
assert_count 'site restore' 0

fixture restore_failure
export FAIL_SITE=restore
expect_exit 1 apply_cutover
assert_count 'site verify' 0
export FAIL_SITE=
expect_exit 0 apply_cutover
assert_count 'runtime apply' 1
assert_count 'site quiesce' 1
assert_count 'site restore' 2
assert_count 'site verify' 1

printf 'Cutover orchestration tests passed.\n'
