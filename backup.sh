#!/usr/bin/env bash
# backup.sh: archive Hatcheck's objects/ and metadata/ directories.
# Keep this script in the Hatcheck project directory (next to objects/ and metadata/).
#
# Writes ~/backups/hatcheck/hatcheck-backup-YYYYMMDD-HHMMSS.tar.gz
# Restore with: ./restore.sh ~/backups/hatcheck/hatcheck-backup-YYYYMMDD-HHMMSS.tar.gz
set -eu

cd "$(dirname "$(readlink -f "$0")")"

dest="$HOME/backups/hatcheck"
mkdir -p "$dest"

file="$dest/hatcheck-backup-$(date +%Y%m%d-%H%M%S).tar.gz"
tar czf "$file" objects metadata
echo "Backup written to $file"
