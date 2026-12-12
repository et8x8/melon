#!/usr/bin/env bash
# 稼働中の gitea で gitea dump を実行し、その出力（zip）を crypt:backup/gitea/ へ転送する。
# リポジトリ直下の Compose プロジェクトに対して実行する（どのディレクトリから実行してもよい）。
# 制約: リポジトリが 1 件も無い場合は gitea dump が失敗する。古いダンプの自動削除は行わない。
set -euo pipefail

cd "$(dirname "$0")/../.."

dest="crypt:backup/gitea/gitea-dump-$(date -u +%Y%m%dT%H%M%SZ).zip"

if ! docker compose exec -T gitea gitea dump -c /etc/gitea/app.ini --file - \
  | docker compose run --rm -T rclone-backup-gitea rcat "$dest"; then
  echo "バックアップに失敗しました。転送途中のファイルを削除します: $dest" >&2
  docker compose run --rm -T rclone-backup-gitea deletefile "$dest" >/dev/null 2>&1 || true
  exit 1
fi

echo "バックアップを転送しました: $dest"
