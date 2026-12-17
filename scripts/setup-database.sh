#!/usr/bin/env bash
# Puts the schema, the two database logins, the workspace and the blog into a
# hosted PostgreSQL database, then writes the Kubernetes secrets that use them.
# Run it on your own machine; needs Docker. Safe to run again: data is kept and
# the two passwords are replaced, so apply the new secrets file afterwards.
#
#   scripts/setup-database.sh
set -euo pipefail
cd "$(dirname "$0")/.."

IMAGE=${HCI_IMAGE:-hci:local}
PSQL_IMAGE=${PSQL_IMAGE:-postgres:16}
NETWORK=${HCI_DOCKER_NETWORK:-bridge}
WORKSPACE=${HCI_WORKSPACE_ID:-01J0000000000000000000HC10}
OUT=${HCI_SECRETS_FILE:-hci-db-secrets.yaml}

URL=${HCI_OWNER_URL:-}
if [ -z "$URL" ]; then
  read -rsp "Database URL (postgres://user:password@host:5432/database?sslmode=require): " URL; echo
fi
case $URL in
  postgres://*@* | postgresql://*@*) ;;
  *) echo "That is not a postgres:// URL with a user in it." >&2; exit 1 ;;
esac
scheme=${URL%%://*}
rest=${URL#*://}
hostpart=${rest##*@}   # host:port/database?options

docker image inspect "$IMAGE" >/dev/null 2>&1 || docker build -t "$IMAGE" .

export HCI_MIGRATE_DATABASE_URL=$URL HCI_WORKSPACE_ID=$WORKSPACE
export HCI_APP_DB_PASSWORD HCI_BLOG_DB_PASSWORD
HCI_APP_DB_PASSWORD=$(openssl rand -hex 24)
HCI_BLOG_DB_PASSWORD=$(openssl rand -hex 24)
# Variables are named, not given, so no secret appears in a process list.
docker run --rm --network "$NETWORK" --entrypoint /migrate \
  -e HCI_MIGRATE_DATABASE_URL -e HCI_WORKSPACE_ID -e HCI_APP_DB_PASSWORD -e HCI_BLOG_DB_PASSWORD \
  "$IMAGE" setup

destination=$(docker run --rm --network "$NETWORK" -e HCI_MIGRATE_DATABASE_URL "$PSQL_IMAGE" \
  sh -c 'psql "$HCI_MIGRATE_DATABASE_URL" -Atc "select id from destinations where kind = '\''owned_blog'\''"')

# A value written as YAML in single quotes only needs its quotes doubled.
q() { printf "'%s'" "$(printf '%s' "$1" | sed "s/'/''/g")"; }
secret() {
  printf -- '---\napiVersion: v1\nkind: Secret\nmetadata: {name: %s, namespace: hci}\nstringData:\n  %s: %s\n' "$1" "$2" "$(q "$3")"
}
umask 077
{
  secret hci-migrate HCI_MIGRATE_DATABASE_URL "$URL"
  secret hci-app HCI_DATABASE_URL "$scheme://hci_app:$HCI_APP_DB_PASSWORD@$hostpart"
  secret hci-blog HCI_BLOG_DATABASE_URL "$scheme://hci_blog_app:$HCI_BLOG_DB_PASSWORD@$hostpart"
} >"$OUT"

cat <<MSG

Schema is in place.
  blog.workspaceId:   $WORKSPACE
  blog.destinationId: $destination

$OUT holds database passwords. Apply it to the cluster, then delete it:
  kubectl create namespace hci
  kubectl apply -f $OUT
  rm $OUT
MSG
