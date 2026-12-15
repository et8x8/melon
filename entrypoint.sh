#!/bin/bash
set -euo pipefail

AGENT=melon
AGENT_HOME=/home/melon
CONFIG_DIR="${AGENT_HOME}/.config/melon"
LOCK_FILE="${CONFIG_DIR}/volume.lock"
STORAGE_DIR=/mnt/storage

fail() { echo "entrypoint: $*" >&2; exit 1; }

# ボリュームロック: コンテナの生存期間中、ファイルディスクリプタ 9 で保持する。
# このボリュームを共有するコンテナ同士は machine-id を共有しており、orcad は別コンテナの
# PID 名前空間内のプロセスを見られないため、orcad 自身のインスタンスロックでは稼働中の
# ホルダーを乗っ取ってしまう可能性がある。このディスクリプタは `setpriv` および
# Orca への最終的な `exec` をまたいで維持される。
# try_lock_volume: 取得できれば成功、別コンテナが保持していれば失敗を返す
try_lock_volume() {
  exec 9>> "${LOCK_FILE}"
  flock -n 9
}

# ------------------------------------------------------------------------------
# root ステージ（イメージは root で entrypoint を起動する）: `melon` を PUID / PGID に
# 対応付け、ボリュームの所有権を合わせてから `melon` に権限を落とし、再びこのスクリプトを
# `melon` として実行する。
# --init-only（app-init サービス）が指定された場合は、所有権の修正と共有ワークスペース
# ディレクトリの準備を終えた時点で終了する。
# ------------------------------------------------------------------------------

# valid_id <value>: 0 を除く正の整数（最大 4294967294）
valid_id() { [[ "$1" =~ ^[1-9][0-9]{0,9}$ ]] && [ "$1" -le 4294967294 ]; }

# ensure_dir <path> <uid> <gid>: ディレクトリが無ければ所有者 <uid>:<gid> で作成する
ensure_dir() { [ -d "$1" ] || install -d -o "$2" -g "$3" "$1"; }

# reown_tree <dir> <cur_uid> <cur_gid> <uid> <gid>: <dir> 内で旧 ID が所有するエントリの
# 所有権を <uid>:<gid> に変更する。旧 ID はコンテナの以前の `melon` の ID および <dir> 自体の
# 所有者（過去の PUID / PGID で作ったボリュームを使い回した場合）とする。
# ホストのディレクトリを配下にバインドマウントしている場合にホスト側のファイルを書き換えない
# よう、他ファイルシステムは除外し（-xdev）、<dir> 配下のマウントポイントは探索から除外する。
# <dir> 自体は最後に変更するため、途中で中断しても旧所有者が残り、次回起動時に修正を再開できる。
reown_tree() {
  local dir="$1" cur_uid="$2" cur_gid="$3" uid="$4" gid="$5" raw mp id
  [ -d "${dir}" ] || return 0
  # findmnt --raw は空白などを \xHH 形式でエスケープするため、デコードして実際のパスを得る
  local prune=()
  while IFS= read -r raw; do
    printf -v mp '%b' "${raw}"
    case "${mp}" in "${dir}"/*) prune+=(-path "${mp}" -prune -o) ;; esac
  done < <(findmnt -rn -o TARGET)
  local old_uids=() old_gids=()
  for id in $(printf '%s\n' "${cur_uid}" "$(stat -c %u "${dir}")" | sort -u); do
    [ "${id}" != 0 ] && [ "${id}" != "${uid}" ] && old_uids+=("${id}")
  done
  for id in $(printf '%s\n' "${cur_gid}" "$(stat -c %g "${dir}")" | sort -u); do
    [ "${id}" != 0 ] && [ "${id}" != "${gid}" ] && old_gids+=("${id}")
  done
  for id in "${old_uids[@]}"; do
    find -P "${dir}" -mindepth 1 -xdev "${prune[@]}" -uid "${id}" -exec chown -h "${uid}" {} +
  done
  for id in "${old_gids[@]}"; do
    find -P "${dir}" -mindepth 1 -xdev "${prune[@]}" -gid "${id}" -exec chgrp -h "${gid}" {} +
  done
  chown -h "${uid}:${gid}" "${dir}"
}

# mount_storage: rclone サービスが NFS で提供するストレージを /mnt/storage にマウントする
mount_storage() {
  local ip opts=port=2049,mountport=2049,vers=3,tcp,nolock,soft
  ip="$(getent hosts rclone | awk 'NR == 1 { print $1 }')"
  [ -n "${ip}" ] || { echo "name not found"; return 1; }
  mount -t nfs -o "${opts},addr=${ip}" "${ip}:/" "${STORAGE_DIR}" 2>/dev/null \
    || mount -t nfs -o "${opts}" "${ip}:/" "${STORAGE_DIR}"
}

# start_storage_mount: マウントが終わるまで /mnt/storage を読み取り専用の空ディレクトリにしておき
# （root を含めて書き込めない）、rclone が準備できるまでバックグラウンドでマウントを再試行する
start_storage_mount() {
  mkdir -p "${STORAGE_DIR}"
  mount -t tmpfs -o ro,size=4k,mode=0755 tmpfs "${STORAGE_DIR}" \
    || fail "failed to prepare ${STORAGE_DIR} (RCLONE_MOUNT=1 needs SYS_ADMIN)"
  (
    exec 9>&-
    local last=none error
    until error="$(mount_storage 2>&1)"; do
      [ "${error}" = "${last}" ] || echo "entrypoint: waiting for rclone: ${error}" >&2
      last="${error}"
      sleep 2
    done
    echo "entrypoint: mounted ${STORAGE_DIR}" >&2
  ) &
}

root_stage() {
  local init_only=0
  if [ "${1:-}" = --init-only ]; then
    init_only=1
    shift
  fi

  local cur_uid cur_gid uid gid p
  cur_uid="$(id -u "${AGENT}")"
  cur_gid="$(id -g "${AGENT}")"
  uid="${PUID:-${cur_uid}}"
  gid="${PGID:-${cur_gid}}"
  valid_id "${uid}" || fail "PUID must be a positive integer other than 0 (got '${uid}')"
  valid_id "${gid}" || fail "PGID must be a positive integer other than 0 (got '${gid}')"

  # 所有権を変更する前にボリュームロックを取得する
  ensure_dir "${AGENT_HOME}/.config" "${cur_uid}" "${cur_gid}"
  ensure_dir "${CONFIG_DIR}" "${cur_uid}" "${cur_gid}"
  if ! try_lock_volume; then
    if [ "${init_only}" = 1 ]; then
      # app が稼働中（ワークスペースディレクトリは作成済み）のため何もしない
      echo "app-init: the volume is in use by a running app container; nothing to do"
      exit 0
    fi
    fail "Another container is using the volume mounted at ${AGENT_HOME}; stop it first."
  fi

  if [ "${uid}" != "${cur_uid}" ] || [ "${gid}" != "${cur_gid}" ]; then
    # 既存のアカウントと ID が重なっても割り当てられるよう、重複を許して変更する
    groupmod -o -g "${gid}" "${AGENT}"
    # passwd エントリのみを書き換える（グループ欄は groupmod で更新済み）。
    # `usermod -u` はホームディレクトリ配下を chown し、配下のバインドマウントにも及ぶため使わない。
    sed -i -E "s/^${AGENT}:x:[0-9]+:[0-9]+:/${AGENT}:x:${uid}:${gid}:/" /etc/passwd
  fi
  for p in "${AGENT_HOME}" /nix; do
    reown_tree "${p}" "${cur_uid}" "${cur_gid}" "${uid}" "${gid}"
  done
  # root で作成したロックファイルも melon の所有にする
  chown "${uid}:${gid}" "${LOCK_FILE}"

  # dind サイドカーと共有する Orca のデフォルトワークスペースディレクトリ
  # （dind はボリュームのこのサブパスをマウントするため、dind 起動前に存在している必要がある）
  ensure_dir "${AGENT_HOME}/orca" "${uid}" "${gid}"
  ensure_dir "${AGENT_HOME}/orca/workspaces" "${uid}" "${gid}"
  [ "${init_only}" = 0 ] || exit 0

  [ "${RCLONE_MOUNT:-}" != 1 ] || start_storage_mount

  # melon に権限を落としてこのスクリプトを melon として再実行する（fd 9 のロックは維持される）
  exec setpriv --reuid="${AGENT}" --regid="${AGENT}" --init-groups \
    env HOME="${AGENT_HOME}" USER="${AGENT}" LOGNAME="${AGENT}" SHELL=/bin/bash \
    "$0" "$@"
}

if [ "${EUID}" = 0 ]; then
  root_stage "$@"
fi
[ "${1:-}" != --init-only ] || fail "--init-only needs the container to start as root"

# ------------------------------------------------------------------------------
# melon ステージ
# ------------------------------------------------------------------------------
INSTANCE_ID_FILE="${CONFIG_DIR}/orca-instance-id"
MACHINE_ID_FILE="${CONFIG_DIR}/machine-id"

mkdir -p "${CONFIG_DIR}"
# root ステージを経ずに起動された場合（`user:` の上書きなど）はここでロックを取得する
if [ "$(readlink /proc/self/fd/9 2>/dev/null || true)" != "${LOCK_FILE}" ]; then
  try_lock_volume || fail "Another container is using the volume mounted at ${AGENT_HOME}; stop it first."
fi

# ボリュームごとに 1 度だけ machine-id を生成する（/etc/machine-id はここへのリンク）。
# Orca はインスタンスロックと認証情報ストレージのキーにこれを使うため、イメージ再ビルドを
# またいで変化してはならない。形式は小文字の 16 進 32 桁で全ゼロ不可（machine-id(5)）。
machine_id="$(cat "${MACHINE_ID_FILE}" 2>/dev/null || true)"
if ! [[ "${machine_id}" =~ ^[0-9a-f]{32}$ ]] || [[ "${machine_id}" =~ ^0+$ ]]; then
  tr -d '-' < /proc/sys/kernel/random/uuid > "${MACHINE_ID_FILE}"
  chmod 0644 "${MACHINE_ID_FILE}"
fi
unset machine_id

# コンテナボリュームごとに一意な ORCA_INSTANCE_ID を永続化する。
# これにより同一イメージから作成したコンテナ間で衝突せず、再起動後もペアリングを維持できる。
if [ -z "${ORCA_INSTANCE_ID:-}" ]; then
  if [ -s "${INSTANCE_ID_FILE}" ]; then
    ORCA_INSTANCE_ID="$(cat "${INSTANCE_ID_FILE}")"
  else
    ORCA_INSTANCE_ID="$(cat /proc/sys/kernel/random/uuid)"
    printf '%s\n' "${ORCA_INSTANCE_ID}" > "${INSTANCE_ID_FILE}"
  fi
  export ORCA_INSTANCE_ID
fi

# ヘッドレス Electron（Orca）用の仮想 X フレームバッファを起動する。/tmp は dind サイドカーと
# 共有されており本コンテナより長く存続するため、前回実行時のロックが残っていると Xvfb の起動が妨げられる。
rm -f /tmp/.X99-lock /tmp/.X11-unix/X99
Xvfb :99 -screen 0 1024x768x24 -nolisten tcp >/dev/null 2>&1 &
export DISPLAY=:99

PORT="${ORCA_PORT:-6768}"
BIND="${ORCA_BIND:-0.0.0.0}"
PAIRING_ADDRESS="${ORCA_PAIRING_ADDRESS:-127.0.0.1}"

echo "Starting Orca remote server (port=${PORT}, bind=${BIND}, pairing-address=${PAIRING_ADDRESS}, instance=${ORCA_INSTANCE_ID})"

# Linux 向けの公式起動形式: `orca-ide serve`（.deb 由来の /usr/bin/orca-ide）。
# Electron サンドボックスは ELECTRON_DISABLE_SANDBOX=1（イメージ ENV）で無効化している。
exec /usr/bin/orca-ide serve \
  --port "${PORT}" \
  --bind "${BIND}" \
  --pairing-address "${PAIRING_ADDRESS}" \
  "$@"
