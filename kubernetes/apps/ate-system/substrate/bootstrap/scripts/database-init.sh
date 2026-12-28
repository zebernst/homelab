#!/usr/bin/env bash
# Creates the database, roles and schemas with the setup scripts kagent and Substrate ship.
# Safe to run again.
set -euo pipefail

psql --no-psqlrc --set=ON_ERROR_STOP=1 --dbname=postgres <<'SQL'
SELECT 'CREATE DATABASE kagent' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'kagent') \gexec
SQL

for app in kagent substrate; do
  psql --no-psqlrc --set=ON_ERROR_STOP=1 --single-transaction --dbname=kagent \
    --set="${app}_schema=${app}" \
    --set="${app}_owner_role=${app}_owner" \
    --set="${app}_owner_user=${app}_owner_user" \
    --set="${app}_readwrite_role=${app}_readwrite" \
    --set="${app}_readwrite_user=${app}_readwrite_user" \
    --command="\\getenv ${app}_owner_password ${app^^}_OWNER_PASSWORD" \
    --command="\\getenv ${app}_readwrite_password ${app^^}_READWRITE_PASSWORD" \
    --file="/scripts/${app}.sql"
done
