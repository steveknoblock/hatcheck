#!/usr/bin/env bash
# backup.sh: archive Hatcheck's objects/ and metadata/ directories, and check
# the archive before calling it good.
# Keep this script in the Hatcheck project directory (next to objects/ and metadata/).
#
#   ./backup.sh              write to ~/backups/hatcheck
#   ./backup.sh /some/dir    write there instead, e.g. another drive
#
# Restore with: ./restore.sh <dir>/hatcheck-backup-YYYYMMDD-HHMMSS.tar.gz
set -euo pipefail
umask 077

dest="${1:-$HOME/backups/hatcheck}"
mkdir -p "$dest"
dest="$(readlink -f "$dest")"

cd "$(dirname "$(readlink -f "$0")")"

for d in objects metadata; do
  [[ -d $d ]] || { echo "backup: no $d/ directory in $PWD" >&2; exit 1; }
done

file="$dest/hatcheck-backup-$(date +%Y%m%d-%H%M%S).tar.gz"
check="$(mktemp -d "$dest/.check.XXXXXX")"
trap 'rm -rf "$check" "$file.partial"' EXIT

# metadata first: an object is written before its log entry, so archiving in
# this order means every entry in the backup has its object, even while the
# server is running. tar exits 1 if a file grew while being read, which the
# check below covers; anything higher is a real failure.
status=0
tar czf "$file.partial" metadata objects || status=$?
(( status <= 1 )) || { echo "backup: tar failed, nothing written" >&2; exit 1; }

tar xzf "$file.partial" -C "$check"
if ! go run ./cmd/hatcheck verify -objects "$check/objects" -meta "$check/metadata"; then
  mv "$file.partial" "$file.unverified"
  echo "backup: FAILED the check, kept as $file.unverified" >&2
  exit 1
fi

mv "$file.partial" "$file"
echo "Backup written and checked: $file"
