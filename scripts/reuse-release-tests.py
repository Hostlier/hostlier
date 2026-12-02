"""Reuse the successful main-branch test job for an exact release commit."""

import json
import os
import subprocess
import sys
import time
from urllib.parse import urlencode


WORKFLOW = "hostlier-controller.yml"
TEST_JOB = "Controller and CLI regression tests"
DISCOVERY_SECONDS = 30
WAIT_SECONDS = 25 * 60
POLL_SECONDS = 10
API_ATTEMPTS = 5
API_BACKOFF_SECONDS = 2


def github_api(path):
    for attempt in range(1, API_ATTEMPTS + 1):
        try:
            raw = subprocess.check_output(["gh", "api", path], timeout=30)
            return json.loads(raw)
        except (subprocess.SubprocessError, json.JSONDecodeError) as error:
            if attempt == API_ATTEMPTS:
                raise
            delay = API_BACKOFF_SECONDS * (2 ** (attempt - 1))
            print(
                f"Transient GitHub API failure on attempt {attempt}/{API_ATTEMPTS} ({error}); retrying in {delay}s.",
                file=sys.stderr,
            )
            time.sleep(delay)


def test_job(actions, run, commit):
    # A retry of failed build jobs can leave the test job in an earlier attempt.
    attempt = run["run_attempt"]
    oldest = 1 if run["status"] == "completed" else attempt
    for attempt in range(attempt, oldest - 1, -1):
        path = f"{actions}/runs/{run['id']}/attempts/{attempt}/jobs?per_page=100"
        for job in github_api(path)["jobs"]:
            if job["name"] == TEST_JOB and job["head_sha"] == commit:
                return job
    return None


def previous_test_url(repository, commit):
    actions = f"repos/{repository}/actions"
    query = urlencode({"branch": "main", "event": "push", "head_sha": commit, "per_page": 100})
    runs_path = f"{actions}/workflows/{WORKFLOW}/runs?{query}"
    start = time.monotonic()
    while time.monotonic() - start < WAIT_SECONDS:
        runs = [
            run for run in github_api(runs_path)["workflow_runs"]
            if run["event"] == "push" and run["head_branch"] == "main"
            and run["head_sha"] == commit and (run.get("head_repository") or {}).get("full_name") == repository
        ]
        if runs:
            run = max(runs, key=lambda item: item["id"])
            test = test_job(actions, run, commit)
            if test and test["status"] == "completed":
                if test["conclusion"] == "success":
                    return test["html_url"]
                raise RuntimeError(f"Main CI tests ended with {test['conclusion']}. {test['html_url']}")
            if run["status"] == "completed":
                raise RuntimeError(f"Main CI ended without a successful test job. {run['html_url']}")
        elif time.monotonic() - start >= DISCOVERY_SECONDS:
            return None
        time.sleep(POLL_SECONDS)
    raise RuntimeError("Timed out waiting for the test job on main. Rerun the release after it finishes.")


def main():
    previous = previous_test_url(os.environ["GITHUB_REPOSITORY"], sys.argv[1])
    if previous:
        print(f"Reusing the successful main CI test job. {previous}")
    else:
        print("No main push CI run found for this commit. Running the shared suite on the tag.")
    with open(os.environ["GITHUB_OUTPUT"], "a", encoding="utf-8") as output:
        output.write(f"reuse={'true' if previous else 'false'}\n")


if __name__ == "__main__":
    try:
        main()
    except (RuntimeError, subprocess.SubprocessError, json.JSONDecodeError) as error:
        sys.exit(str(error))
