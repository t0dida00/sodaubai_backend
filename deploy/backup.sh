#!/bin/sh
# Dumps the database to ~/backups and keeps the 7 newest dumps.
# Nightly from cron: 0 3 * * * /home/deploy/sodaubai/backup.sh
set -eu
cd "$(dirname "$0")"
dir="$HOME/backups"
mkdir -p "$dir"
file="$dir/sodaubai-$(date +%Y%m%d-%H%M%S).sql.gz"
docker compose exec -T postgres pg_dump -U sodaubai sodaubai | gzip > "$file.part"
mv "$file.part" "$file"
ls -1t "$dir"/sodaubai-*.sql.gz | tail -n +8 | xargs -r rm --
