#!/usr/bin/env bash
# restore.sh: replace objects/ and metadata/ with the contents of a backup.
# Keep this script in the Hatcheck project directory.
#
#   ./restore.sh [--force] <dir>/hatcheck-backup-YYYYMMDD-HHMMSS.tar.gz
#
# Stop the server first. Nothing is deleted: the old directories are renamed
# to objects.before-restore-<time> and metadata.before-restore-<time>.
# --force restores a backup that fails the check.
set -euo pipefail

usage() { echo "usage: $0 [--force] <backup.tar.gz>" >&2; exit 1; }

force=
if [[ ${1:-} == --force ]]; then force=1; shift; fi
[[ $# -eq 1 ]] || usage
[[ -f $1 ]] || { echo "restore: no such file: $1" >&2; exit 1; }
archive="$(readlink -f "$1")"

cd "$(dirname "$(readlink -f "$0")")"

# 8090 is hardcoded in server/main.go.
if (exec 3<>/dev/tcp/127.0.0.1/8090) 2>/dev/null; then
  echo "restore: something is listening on port 8090. Stop the server first." >&2
  exit 1
fi

tmp="$(mktemp -d ./restore-tmp.XXXXXX)"
trap 'rm -rf "$tmp"' EXIT

tar xzf "$archive" -C "$tmp" metadata objects ||
  { echo "restore: cannot unpack the backup. Nothing was changed." >&2; exit 1; }

if ! go run ./cmd/hatcheck verify -objects "$tmp/objects" -meta "$tmp/metadata"; then
  if [[ -z $force ]]; then
    echo "restore: the backup failed the check. Nothing was changed." >&2
    echo "restore: use --force to restore it anyway." >&2
    exit 1
  fi
  echo "restore: restoring despite the problems above (--force)" >&2
fi

stamp="$(date +%Y%m%d-%H%M%S)"
for d in objects metadata; do
  [[ ! -e $d.before-restore-$stamp ]] ||
    { echo "restore: $d.before-restore-$stamp already exists, try again" >&2; exit 1; }
done
for d in objects metadata; do
  if [[ -e $d ]]; then mv "$d" "$d.before-restore-$stamp"; fi
  mv "$tmp/$d" "$d"
done

echo "Restored from $archive"
echo "The previous data is in objects.before-restore-$stamp and metadata.before-restore-$stamp"
