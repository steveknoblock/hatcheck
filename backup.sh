#!/usr/bin/env bash
# backup.sh: archive Hatcheck's objects/ and metadata/ directories, and check
# the archive before calling it good.
# Keep this script in the Hatcheck project directory (next to objects/ and metadata/).
#
#   ./backup.sh              write to ~/backups/hatcheck
#   ./backup.sh /some/dir    write there instead, e.g. another drive; it must exist
#
# Restore with: ./restore.sh <dir>/hatcheck-backup-YYYYMMDD-HHMMSS.tar.gz
set -euo pipefail
umask 077

# The default folder is created if need be. A folder named on the command line
# must already exist, so that a mistyped path does not quietly become a new one.
if [[ $# -gt 0 ]]; then
  dest="$1"
  [[ -d $dest ]] || { echo "backup: no such folder: $dest (create it first)" >&2; exit 1; }
else
  dest="$HOME/backups/hatcheck"
  mkdir -p "$dest"
fi
dest="$(readlink -f "$dest")"

cd "$(dirname "$(readlink -f "$0")")"

for d in objects metadata; do
  [[ -d $d ]] || { echo "backup: no $d/ directory in $PWD" >&2; exit 1; }
done

name="hatcheck-backup-$(date +%Y%m%d-%H%M%S).tar.gz"
file="$dest/$name"
# Build and check the archive here, so that only the finished file reaches the
# destination, which may be a synced folder such as Dropbox. This needs room
# for the archive and an unpacked copy of the store.
work="$(mktemp -d ./backup-tmp.XXXXXX)"
trap 'rm -rf "$work" "$file.partial"' EXIT

# metadata first: an object is written before its log entry, so archiving in
# this order means every entry in the backup has its object, even while the
# server is running. tar exits 1 if a file grew while being read, which the
# check below covers; anything higher is a real failure.
status=0
tar czf "$work/$name" metadata objects || status=$?
(( status <= 1 )) || { echo "backup: tar failed, nothing written" >&2; exit 1; }

mkdir "$work/check"
tar xzf "$work/$name" -C "$work/check"
result=0
go run ./cmd/hatcheck verify -objects "$work/check/objects" -meta "$work/check/metadata" || result=$?
(( result == 0 )) || file="$file.unverified"

# Copy under a temporary name and rename, so that the final name only ever
# holds a whole archive.
cp "$work/$name" "$file.partial"
cmp -s "$work/$name" "$file.partial" || { echo "backup: the copy in $dest differs, nothing written" >&2; exit 1; }
mv "$file.partial" "$file"

if (( result != 0 )); then
  echo "backup: FAILED the check, kept as $file" >&2
  exit 1
fi
echo "Backup written and checked: $file"
