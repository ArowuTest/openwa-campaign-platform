#!/bin/sh
# Run only on the isolated local PostgreSQL lab. Create each database from
# scratch so no operator records or provider routes can enter this test.
set -eu
cd "$(dirname "$0")/.."
export PGHOST=127.0.0.1 PGPORT=55893 PGUSER=postgres
unset PGSERVICE PGHOSTADDR PGOPTIONS PGDATABASE
work=$(mktemp -d)
db=""
cleanup() {
  if [ -n "$db" ]; then dropdb "$db"; fi
  rm -f "$work/campaign-worker"
  rmdir "$work"
}
trap cleanup EXIT
export OPENWA_QA_WORKER_BINARY="$work/campaign-worker"
go build -o "$OPENWA_QA_WORKER_BINARY" ./cmd/campaign-worker
for outcome in accepted ambiguous rejected; do
  name="openwa_positive_$$"
  createdb "$name"
  db="$name"
  for migration in database/migrations/*.sql database/bootstrap/002_service_roles.sql; do
    psql -Xq -v ON_ERROR_STOP=1 -d "$db" -f "$migration" >/dev/null
  done
  export POSTGRES_OFFLINE_WORKER_DATABASE_URL="postgres://postgres@127.0.0.1:55893/$db?sslmode=disable"
  export OPENWA_QA_GATEWAY_OUTCOME="$outcome"
  go test ./internal/dispatch -run '^TestPostgreSQLLoopbackCampaignWorker$' -count=1 -v
  dropdb "$db"
  db=""
done
