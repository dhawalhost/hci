#!/usr/bin/env bash
# Releases are git tags v0.MINOR.PATCH on main. One version covers every program
# (api, worker, blog, admin, migrate): they share one image and one database.
#
#   scripts/release.sh tag v0.2.0      check, then create the tag locally (nothing is pushed)
#   scripts/release.sh deploy v0.2.0   point the Helm chart at the released image
#
# Pushing the tag (git push origin v0.2.0) makes CI test and build ghcr.io/<repo>:v0.2.0,
# create the GitHub release, then run `deploy` and push the chart, which puts it live.
set -euo pipefail
cd "$(dirname "$0")/.."

cmd="${1:-}" version="${2:-}"
[[ "$cmd" =~ ^(tag|deploy)$ && "$version" =~ ^v0\.[0-9]+\.[0-9]+$ ]] || {
  echo "usage: $0 tag|deploy v0.MINOR.PATCH" >&2
  exit 2
}

case "$cmd" in
tag)
  [[ "$(git rev-parse --abbrev-ref HEAD)" == main ]] || { echo "releases are cut from main" >&2; exit 1; }
  [[ -z "$(git status --porcelain)" ]] || { echo "the working tree has changes; commit or stash them first" >&2; exit 1; }
  git fetch -q origin main --tags
  [[ "$(git rev-parse HEAD)" == "$(git rev-parse origin/main)" ]] || { echo "main differs from origin/main; push or pull first" >&2; exit 1; }
  ! git rev-parse -q --verify "refs/tags/$version" >/dev/null || { echo "$version already exists" >&2; exit 1; }
  latest="$(git tag --list 'v0.*.*' | sort -V | tail -1)"
  if [[ -n "$latest" && "$(printf '%s\n%s\n' "$latest" "$version" | sort -V | tail -1)" != "$version" ]]; then
    echo "$version is not newer than $latest" >&2
    exit 1
  fi
  git tag -a "$version" -m "$version"
  echo "Tagged $version at $(git rev-parse --short HEAD) (latest before: ${latest:-none})."
  echo "Next: git push origin $version"
  echo "CI then builds the image and puts it live. It tests first, unless main already passed on this commit."
  ;;
deploy)
  git rev-parse -q --verify "refs/tags/$version" >/dev/null || { echo "$version is not tagged here" >&2; exit 1; }
  plain="${version#v}"
  sed -i.bak -E "s|^(  tag: )\"[^\"]*\".*|\1\"$version\"  # the release; see docs/RELEASING.md|" deploy/helm/hci/values.yaml
  sed -i.bak -E "s|^appVersion: .*|appVersion: \"$plain\"|; s|^version: .*|version: $plain|" deploy/helm/hci/Chart.yaml
  rm -f deploy/helm/hci/values.yaml.bak deploy/helm/hci/Chart.yaml.bak
  git --no-pager diff --stat -- deploy
  echo "Review, commit and push to deploy $version."
  ;;
esac
