#!/usr/bin/env bash
#
# deploy.sh — install a goback-server release built by GitHub Actions.
#
# If the head of master has no build-<commit> release yet, starts the Release
# workflow and waits for it. Then downloads the release, copies it to the goback
# host, switches the /opt/goback/bin/goback-server symlink and restarts the
# service. If the new build doesn't come up, it switches back to the previous
# one. Keeps the newest three builds on the host. Run it again with an older
# commit to roll back.
#
# Refuses to run while a workflow is active or during the daily backup window.
#
# Usage:
#   scripts/deploy.sh                      # build (if needed) and deploy origin/master
#   scripts/deploy.sh <commit>             # deploy an existing release
#   scripts/deploy.sh --check [<commit>]   # download and check only, no changes
#
# Environment: GOBACK_SSH (default root@goback),
#              GOBACK_URL (default https://goback.d.ne4.org)
set -euo pipefail

SSH_HOST="${GOBACK_SSH:-root@goback}"
URL="${GOBACK_URL:-https://goback.d.ne4.org}"
ASSET="goback-server-linux-amd64"

# The backup window, as HHMM in the timezone of the cron schedule.
WINDOW_TZ="Australia/Perth"
WINDOW_START=1200
WINDOW_END=1700

die() { echo "error: $*" >&2; exit 1; }

# Print a dotted field of /api/status, e.g. active_workflow.status.state.
status_field() {
  curl -sf --max-time 10 "$URL/api/status" | python3 -c '
import json, sys
v = json.load(sys.stdin)
for key in sys.argv[1].split("."):
    v = v[key]
print(v)' "$1"
}

# Fail unless it is outside the backup window and no workflow is running.
require_idle() {
  local now state
  now="$((10#$(TZ="$WINDOW_TZ" date +%H%M)))"
  if (( now >= WINDOW_START && now < WINDOW_END )); then
    die "inside the backup window ($WINDOW_START-$WINDOW_END $WINDOW_TZ)"
  fi
  state="$(status_field active_workflow.status.state)" || die "could not read $URL/api/status"
  [[ "$state" == "idle" ]] || die "goback is not idle (state: $state)"
}

# Print the id of the latest manual Release run for a commit, if there is one.
latest_run() {
  gh run list --workflow release.yml --commit "$1" --event workflow_dispatch \
    --limit 1 --json databaseId --jq '.[0].databaseId // empty'
}

# Start the Release workflow on master and wait until it has finished.
build_release() {
  local before run=""
  before="$(latest_run "$1")"
  gh workflow run release.yml --ref master
  for _ in $(seq 1 30); do
    sleep 2
    run="$(latest_run "$1")"
    [[ -n "$run" && "$run" != "$before" ]] && break
    run=""
  done
  [[ -n "$run" ]] || die "the Release workflow did not start for $1"
  gh run watch "$run" --exit-status --interval 10 >/dev/null ||
    die "the Release workflow failed: gh run view $run --log-failed"
}

CHECK=false
if [[ "${1:-}" == "--check" ]]; then
  CHECK=true
  shift
fi
(( $# <= 1 )) || die "usage: scripts/deploy.sh [--check] [<commit>]"

cd "$(git rev-parse --show-toplevel)"
git fetch --quiet origin master
COMMIT="$(git rev-parse --verify --quiet "${1:-origin/master}^{commit}")" || die "unknown commit: $1"
SHA="${COMMIT:0:7}"

require_idle

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

if ! gh release view "build-$SHA" >/dev/null 2>&1; then
  $CHECK && die "no release for $SHA"
  [[ "$COMMIT" == "$(git rev-parse origin/master)" ]] ||
    die "no release for $SHA, and only the head of master can be built"
  echo "No release for $SHA yet, building it on GitHub ..."
  build_release "$COMMIT"
fi

echo "Downloading release build-$SHA ..."
gh release download "build-$SHA" --dir "$TMP" --pattern "$ASSET*"
(cd "$TMP" && shasum -a 256 -c "$ASSET.sha256")

if $CHECK; then
  echo "OK: build-$SHA can be deployed to $SSH_HOST"
  exit 0
fi

echo "Copying to $SSH_HOST ..."
scp -q "$TMP/$ASSET" "$SSH_HOST:/opt/goback/bin/.goback-server.$SHA.new"

# The build may have taken a while, so check again right before the restart.
require_idle

echo "Installing and restarting ..."
ssh "$SSH_HOST" bash -s -- "$SHA" <<'REMOTE'
set -euo pipefail
SHA="$1"
KEEP=3
cd /opt/goback/bin

new="goback-server.$SHA"
prev="$(readlink goback-server)"

chown goback:goback ".$new.new"
chmod 755 ".$new.new"
version="$("./.$new.new" --version)"
if ! grep -qx "Commit: $SHA" <<<"$version"; then
  echo "error: binary reports the wrong commit:" >&2
  echo "$version" >&2
  rm -f ".$new.new"
  exit 1
fi
mv -f ".$new.new" "$new"

# Point the symlink at a build, restart, and wait for the service to answer.
activate() {
  ln -sfn "$1" goback-server
  chown -h goback:goback goback-server
  systemctl restart goback-server || return 1
  for _ in $(seq 1 20); do
    sleep 1
    if systemctl is-active --quiet goback-server &&
      curl -skf --max-time 2 -o /dev/null https://localhost/health; then
      return 0
    fi
  done
  return 1
}

if ! activate "$new"; then
  echo "error: $new did not come up, switching back to $prev" >&2
  journalctl -u goback-server -n 20 --no-pager >&2
  activate "$prev" || echo "error: $prev did not come up either" >&2
  exit 1
fi

# Keep the newest builds, and never remove the running or the previous one.
touch "$new"
ls -t | grep '^goback-server\.' | tail -n "+$((KEEP + 1))" | while read -r old; do
  if [[ "$old" != "$new" && "$old" != "$prev" ]]; then
    rm -f -- "$old"
    echo "Removed old build $old"
  fi
done
REMOTE

RUNNING="$(status_field server.build.git_commit)" || die "deployed, but could not read $URL/api/status"
[[ "$RUNNING" == "$SHA" ]] || die "$URL reports commit $RUNNING, expected $SHA"
echo "Done: $URL is running $SHA"
