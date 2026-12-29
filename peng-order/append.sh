#!/usr/bin/env bash
# Runs `peng order append` on the checked-out branch and pushes the result,
# starting again from the new tip when the branch moved. Run by action.yml.
#
# Env: PENG_BIN, REF (the ref the workflow runs for, refs/heads/<branch>),
# and PENG_SCRATCH_DSN for Postgres. It resets the checkout, so it runs only in GitHub Actions.
set -euo pipefail

if [ "${GITHUB_ACTIONS:-}" != true ]; then
  echo "append.sh resets the checkout; it runs only in GitHub Actions. Locally, use: peng order append --dry-run" >&2
  exit 2
fi

case "${REF:-}" in
  refs/heads/?*) BRANCH=${REF#refs/heads/} ;;
  *) echo "::error::append runs on pushes to main, not for ${REF:-an unknown ref}"; exit 2 ;;
esac
# The order file must be the only thing the commit below contains.
if ! git diff --quiet HEAD; then
  echo "::error::an earlier step changed tracked files; run append on a clean checkout:"
  git diff --stat HEAD
  exit 2
fi

for _ in 1 2 3 4 5; do
  # A failure can still have added lines: push them, then fail.
  status=0
  "$PENG_BIN" order append || status=$?
  if git diff --quiet; then
    echo "sha=$(git rev-parse HEAD)" >> "$GITHUB_OUTPUT"
    exit "$status"
  fi
  git -c user.name='github-actions[bot]' \
    -c user.email='41898282+github-actions[bot]@users.noreply.github.com' \
    commit --quiet --all -m 'Record the migration order'
  if git push origin "HEAD:refs/heads/$BRANCH"; then
    echo "sha=$(git rev-parse HEAD)" >> "$GITHUB_OUTPUT"
    exit "$status"
  fi
  echo "Could not push; trying again from the latest $BRANCH."
  git fetch --quiet origin "refs/heads/$BRANCH"
  git reset --quiet --hard FETCH_HEAD
done
echo "::error::could not push the migration order to $BRANCH; does the job have contents: write, and may it push to this branch?"
exit 1
