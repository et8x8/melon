#!/bin/bash
set -euo pipefail

AGENT=melon
AGENT_HOME=/home/melon
CONFIG_DIR="${AGENT_HOME}/.config/melon"
LOCK_FILE="${CONFIG_DIR}/volume.lock"

fail() { echo "entrypoint: $*" >&2; exit 1; }

# コンテナの生存期間中、ファイルディスクリプタ 9 でボリュームロックを保持する。
# このボリュームを共有するコンテナ同士は machine-id を共有しており、orcad は別コンテナの
# PID 名前空間内のプロセスを見られないため、orcad 自身のインスタンスロックでは稼働中の
# ホルダーを乗っ取ってしまう可能性がある。このディスクリプタは `setpriv` および
# Orca への最終的な `exec` をまたいで維持される。
hold_volume_lock() {
  # fd 9 で既に保持済み（melon として再実行する前に root ステージで取得済み）
  if [ "$(readlink /proc/self/fd/9 2>/dev/null || true)" = "${LOCK_FILE}" ] && flock -n 9; then
    return 0
  fi
  exec 9>> "${LOCK_FILE}"
  if ! flock -n 9; then
    echo "Another container is using the volume mounted at ${AGENT_HOME}; stop it first." >&2
    exit 1
  fi
}

# ------------------------------------------------------------------------------
# root ステージ（イメージは root で entrypoint を起動する）: `melon` を PUID / PGID に
# 対応付け、ボリュームの所有権を修正してから `melon` に権限を落とし、再びこのスクリプトを
# `melon` として実行する。ここではシステムディレクトリのみの PATH を設定し、Ubuntu 標準の
# コマンドだけを絶対パスで実行する（ユーザー書き込み可能な PATH 上のものは root で実行しない）。
# --init-only（melon-home-init サービス）が指定された場合は、所有権の修正と共有ワークスペース
# ディレクトリの準備を終えた時点で終了する。
#
# 各パスは使用前に検証し（シンボリックリンクでないこと、/home/melon と同じマウント上である
# こと）、所有権の修正ではシンボリックリンクをたどらず、他のマウントにも越境しない。検証と
# 後続の chown は別コマンドであるため、その間に理論上の競合状態が残るが、これは受容・文書化
# された制限事項である（basic-design §6.6）。
# ------------------------------------------------------------------------------

# valid_id <value>: 0 を除く正の整数（最大 4294967294）
valid_id() { [[ "$1" =~ ^[1-9][0-9]{0,9}$ ]] && [ "$1" -le 4294967294 ]; }

# same_mount <path>: <path> が /home/melon（melon-home ボリューム）と同じマウント上にあること
# （配下に配置されたバインドマウントなど別マウント上ではないこと）
mount_of() { /usr/bin/findmnt -n -o TARGET --target "$1" 2>/dev/null || true; }
same_mount() {
  local m
  m="$(mount_of "$1")"
  [ -n "${m}" ] && [ "${m}" = "$(mount_of "${AGENT_HOME}")" ]
}

# safe_dir <path> <uid> <gid>: <path> を /home/melon 配下のディレクトリとして使用する。
# シンボリックリンクや別マウントは拒否し、存在しない場合は所有者 <uid>:<gid> で作成する。
safe_dir() {
  [ -L "$1" ] && fail "refusing to use $1: it is a symlink"
  if [ ! -e "$1" ]; then
    /usr/bin/install -d -o "$2" -g "$3" -m 0755 "$1"
  fi
  [ -d "$1" ] || fail "refusing to use $1: it is not a directory"
  same_mount "$1" || fail "refusing to use $1: it is not on the volume mounted at ${AGENT_HOME}"
}

# free_ids <uid> <gid> <cur_uid> <cur_gid>: 他のアカウントから対象 ID を解放する。
# 一般ログインアカウント（ID >= 1000、例: Ubuntu の `ubuntu`）は削除し、
# システムアカウントやシステムグループの場合はマッピングを拒否する。
free_ids() {
  local uid="$1" gid="$2" cur_uid="$3" cur_gid="$4" name acct acct_uid
  if [ "${uid}" != "${cur_uid}" ]; then
    name="$(/usr/bin/getent passwd "${uid}" | /usr/bin/cut -d: -f1 || true)"
    if [ -n "${name}" ] && [ "${name}" != "${AGENT}" ]; then
      [ "${uid}" -ge 1000 ] || fail "PUID ${uid} belongs to the system account '${name}'"
      /usr/sbin/userdel "${name}"
    fi
  fi
  if [ "${gid}" != "${cur_gid}" ]; then
    name="$(/usr/bin/getent group "${gid}" | /usr/bin/cut -d: -f1 || true)"
    if [ -n "${name}" ] && [ "${name}" != "${AGENT}" ]; then
      [ "${gid}" -ge 1000 ] || fail "PGID ${gid} belongs to the system group '${name}'"
      while IFS=: read -r acct _ acct_uid _; do
        [ "${acct}" != "${AGENT}" ] || continue
        [ "${acct_uid}" -ge 1000 ] || fail "PGID ${gid} is the primary group of the system account '${acct}'"
        /usr/sbin/userdel "${acct}"
      done < <(/usr/bin/getent passwd | /usr/bin/awk -F: -v g="${gid}" '$4 == g')
      if /usr/bin/getent group "${gid}" >/dev/null; then
        /usr/sbin/groupdel "${name}"
      fi
    fi
    /usr/sbin/groupmod -g "${gid}" "${AGENT}"
  fi
}

# reown_tree <dir> <cur_uid> <cur_gid> <uid> <gid>: <dir> 内で旧 ID が所有するエントリの
# 所有権を <uid>:<gid> に変更する。旧 ID はコンテナの以前の `melon` の ID および <dir> 自体の
# 所有者（過去の PUID / PGID や中断された実行で残ったもの）とし、root（0）は対象にしない。
# シンボリックリンクはたどらず（find -P、chown -h / chgrp -h）、他ファイルシステムは除外し
# （-xdev）、<dir> 配下のマウントポイントは探索から除外する。<dir> 自体は最後に変更するため、
# 途中で中断しても旧所有者が残り、次回起動時に修正を再開できる。
reown_tree() {
  local dir="$1" cur_uid="$2" cur_gid="$3" uid="$4" gid="$5" mounts raw mp id
  [ -d "${dir}" ] && [ ! -L "${dir}" ] || return 0
  # findmnt --raw は安全でない文字（空白やバックスラッシュ等）を \xHH 形式でエスケープするため、
  # デコードして実際のパスを取得する。
  mounts="$(/usr/bin/findmnt -rn -o TARGET)" || fail "refusing to change ownership: cannot list mount points"
  local prune=()
  while IFS= read -r raw; do
    printf -v mp '%b' "${raw}"
    case "${mp}" in
      "${dir}"/*)
        case "${mp}" in *[\*\?\[\\]*) fail "refusing to change ownership: unsupported mount point path ${raw}" ;; esac
        prune+=(-path "${mp}" -prune -o)
        ;;
    esac
  done <<< "${mounts}"
  local old_uids=() old_gids=()
  for id in $(printf '%s\n' "${cur_uid}" "$(/usr/bin/stat -c %u "${dir}")" | /usr/bin/sort -u); do
    [ "${id}" != 0 ] && [ "${id}" != "${uid}" ] && old_uids+=("${id}")
  done
  for id in $(printf '%s\n' "${cur_gid}" "$(/usr/bin/stat -c %g "${dir}")" | /usr/bin/sort -u); do
    [ "${id}" != 0 ] && [ "${id}" != "${gid}" ] && old_gids+=("${id}")
  done
  for id in "${old_uids[@]}"; do
    /usr/bin/find -P "${dir}" -mindepth 1 -xdev "${prune[@]}" -uid "${id}" -exec /usr/bin/chown -h "${uid}" {} +
  done
  for id in "${old_gids[@]}"; do
    /usr/bin/find -P "${dir}" -mindepth 1 -xdev "${prune[@]}" -gid "${id}" -exec /usr/bin/chgrp -h "${gid}" {} +
  done
  for id in "${old_uids[@]}"; do
    [ "$(/usr/bin/stat -c %u "${dir}")" = "${id}" ] && /usr/bin/chown -h "${uid}" "${dir}"
  done
  for id in "${old_gids[@]}"; do
    [ "$(/usr/bin/stat -c %g "${dir}")" = "${id}" ] && /usr/bin/chgrp -h "${gid}" "${dir}"
  done
  return 0
}

root_stage() {
  local init_only=0
  if [ "${1:-}" = --init-only ]; then
    init_only=1
    shift
  fi
  local user_path="${PATH}"
  export PATH=/usr/sbin:/usr/bin:/sbin:/bin

  local cur_uid cur_gid uid gid p
  cur_uid="$(/usr/bin/id -u "${AGENT}")"
  cur_gid="$(/usr/bin/id -g "${AGENT}")"
  uid="${PUID:-${cur_uid}}"
  gid="${PGID:-${cur_gid}}"
  valid_id "${uid}" || fail "PUID must be a positive integer other than 0 (got '${uid}')"
  valid_id "${gid}" || fail "PGID must be a positive integer other than 0 (got '${gid}')"

  # 所有権を変更する前にボリュームロックを取得する
  [ -n "$(mount_of "${AGENT_HOME}")" ] || fail "cannot determine the mount of ${AGENT_HOME}"
  safe_dir "${AGENT_HOME}/.config" "${cur_uid}" "${cur_gid}"
  safe_dir "${CONFIG_DIR}" "${cur_uid}" "${cur_gid}"
  [ -L "${LOCK_FILE}" ] && fail "refusing to use ${LOCK_FILE}: it is a symlink"
  [ ! -e "${LOCK_FILE}" ] || [ -f "${LOCK_FILE}" ] || fail "${LOCK_FILE} is not a regular file"
  exec 9>> "${LOCK_FILE}"
  same_mount "${LOCK_FILE}" || fail "refusing to use ${LOCK_FILE}: it is not on the volume mounted at ${AGENT_HOME}"
  if ! /usr/bin/flock -n 9; then
    if [ "${init_only}" = 1 ]; then
      # melon が稼働中（ワークスペースディレクトリは作成済み）のため何もしない
      echo "melon-home-init: the volume is in use by a running melon; nothing to do"
      exit 0
    fi
    fail "Another container is using the volume mounted at ${AGENT_HOME}; stop it first."
  fi
  /usr/bin/chown -h "${cur_uid}:${cur_gid}" "${LOCK_FILE}"

  free_ids "${uid}" "${gid}" "${cur_uid}" "${cur_gid}"
  if [ "${uid}" != "${cur_uid}" ] || [ "${gid}" != "${cur_gid}" ]; then
    # passwd エントリのみを書き換える（グループ欄は groupmod で更新済み）。
    # `usermod -u` を使うとホームディレクトリも chown され、配下のマウントにも越境してしまう。
    /usr/bin/sed -i -E "s/^${AGENT}:x:[0-9]+:[0-9]+:/${AGENT}:x:${uid}:${gid}:/" /etc/passwd
    [ "$(/usr/bin/id -u "${AGENT}"):$(/usr/bin/id -g "${AGENT}")" = "${uid}:${gid}" ] \
      || fail "could not map ${AGENT} to ${uid}:${gid}"
  fi
  for p in "${AGENT_HOME}" /nix /var/lib/hermes-install-state; do
    reown_tree "${p}" "${cur_uid}" "${cur_gid}" "${uid}" "${gid}"
  done
  /usr/bin/chown -h "${uid}:${gid}" "${LOCK_FILE}"

  # dind サイドカーと共有する Orca のデフォルトワークスペースディレクトリ
  # （dind はボリュームのこのサブパスをマウントするため、dind 起動前に存在している必要がある）
  safe_dir "${AGENT_HOME}/orca" "${uid}" "${gid}"
  safe_dir "${AGENT_HOME}/orca/workspaces" "${uid}" "${gid}"
  [ "${init_only}" = 0 ] || exit 0

  # melon に権限を落としてこのスクリプトを melon として再実行する（fd 9 のロックは維持される）
  exec /usr/bin/setpriv --reuid="${AGENT}" --regid="${AGENT}" --init-groups --inh-caps=-all \
    /usr/bin/env PATH="${user_path}" HOME="${AGENT_HOME}" USER="${AGENT}" LOGNAME="${AGENT}" SHELL=/bin/bash \
    "$0" "$@"
}

if [ "${EUID}" = 0 ]; then
  root_stage "$@"
fi
[ "${1:-}" != --init-only ] || fail "--init-only needs the container to start as root"

# ------------------------------------------------------------------------------
# melon ステージ
# ------------------------------------------------------------------------------
if [ -n "${PUID:-}${PGID:-}" ] && [ "$(/usr/bin/id -u):$(/usr/bin/id -g)" != "${PUID:-$(/usr/bin/id -u)}:${PGID:-$(/usr/bin/id -g)}" ]; then
  fail "PUID / PGID need the container to start as root (do not override the user)"
fi
[ "${HOME}" = "${AGENT_HOME}" ] || fail "HOME must be ${AGENT_HOME}"

INSTANCE_ID_FILE="${CONFIG_DIR}/orca-instance-id"
MACHINE_ID_FILE="${CONFIG_DIR}/machine-id"

mkdir -p "${CONFIG_DIR}"
hold_volume_lock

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
# HERMES_HOME（/home/melon ボリューム上の Hermes Agent ユーザーデータ）を準備する。
# ランタイムはイメージ層にある読み取り専用の /opt/hermes を使用する。ここでは公式イメージの
# 起動フック（docker/stage2-hook.sh）のうち、非 root・非 s6 コンテナに該当する部分のみを行う
# （ディレクトリの作成、初回起動時の設定シード、設定スキーマのマイグレーション、同梱スキルの同期）。
# 失敗してもログ出力にとどめ、Orca の起動は止めない。
#
# ランタイムはイメージ側に保持する。HERMES_INSTALL_STATE_DIR（イメージ ENV）により、すべての
# Hermes プロセスは /opt/hermes に同梱された固定環境を選択して依存関係の変更を拒否し、
# HERMES_DISABLE_LAZY_INSTALLS=1 によりオンデマンドインストールを無効化する。
# 公式の起動時依存関係リフレッシュ（データボリューム上に環境を再構築する処理）は実行しない。
# ボリューム上の既存データはそのまま維持する。
#
# Python は /opt/hermes から -I（分離モード）で実行し、書き込み可能なボリューム上のもの
# （カレントディレクトリ、PYTHONPATH、ユーザー site-packages）がイメージ内のモジュールを
# 覆い隠さないようにする。
hermes_refuse_symlink() {
  # HERMES_HOME から対象パスまでの経路上にシンボリックリンクがある場合は書き込みを拒否する
  local path="$1"
  while [ -n "${path}" ] && [ "${path}" != "/" ]; do
    if [ -L "${path}" ]; then
      echo "[hermes] Warning: refusing to write through symlinked path ${path}" >&2
      return 0
    fi
    [ "${path}" = "${HERMES_HOME}" ] && break
    path="$(dirname "${path}")"
  done
  return 1
}

hermes_seed() {
  # hermes_seed <HERMES_HOME 内の配置先> </opt/hermes 内のコピー元> [パーミッション]
  local dest="${HERMES_HOME}/$1" src="/opt/hermes/$2" mode="${3:-}"
  hermes_refuse_symlink "${dest}" && return 0
  if [ ! -e "${dest}" ] && [ -f "${src}" ]; then
    if [ -n "${mode}" ]; then
      (umask 077 && cp "${src}" "${dest}")
    else
      cp "${src}" "${dest}"
    fi
  fi
  if [ -n "${mode}" ] && [ -f "${dest}" ]; then
    chmod "${mode}" "${dest}"
  fi
}

prepare_hermes_home() {
  local install_dir=/opt/hermes
  local python="${install_dir}/.venv/bin/python"
  [ -x "${python}" ] || return 0
  : "${HERMES_HOME:=${HOME}/.hermes}"
  export HERMES_HOME
  cd "${install_dir}"

  if [ -L "${HERMES_HOME}" ]; then
    echo "[hermes] Warning: ${HERMES_HOME} is a symlink; skipping HERMES_HOME preparation" >&2
    return 0
  fi
  local d
  for d in backups cron sessions logs logs/gateways hooks memories skills skins plans workspace home pairing platforms/pairing; do
    hermes_refuse_symlink "${HERMES_HOME}/${d}" || mkdir -p "${HERMES_HOME}/${d}"
  done

  # 初回起動時の設定シード（既存ファイルは上書きしない）。秘密情報ファイルは
  # 既存のものを含め所有者のみ読み書き可能に保つ。
  hermes_seed .env .env.example 600
  hermes_seed config.yaml cli-config.yaml.example
  hermes_seed SOUL.md docker/SOUL.md
  if [ -f "${HERMES_HOME}/auth.json" ] && ! hermes_refuse_symlink "${HERMES_HOME}/auth.json"; then
    chmod 600 "${HERMES_HOME}/auth.json"
  fi

  # install-method のスタンプは /opt/hermes 側にあるため、データディレクトリに残った古いコピーを削除する
  if [ -f "${HERMES_HOME}/.install_method" ] && [ "$(tr -d '[:space:]' < "${HERMES_HOME}/.install_method")" = "docker" ]; then
    rm -f "${HERMES_HOME}/.install_method"
  fi

  # イメージ更新後の設定スキーママイグレーション（リモート設定の場合はスキップ）。
  # config.yaml と .env を読み書きし、backups/config に書き込むため、
  # これらのいずれかがシンボリックリンクを経由する場合はスキップする。
  local p migrate=1
  for p in config.yaml .env auth.json backups backups/config; do
    if hermes_refuse_symlink "${HERMES_HOME}/${p}"; then
      echo "[hermes] Warning: skipping config migration (symlink at ${HERMES_HOME}/${p})" >&2
      migrate=0
      break
    fi
  done
  local backend=""
  [ "${migrate}" = 1 ] && \
  backend="$("${python}" -I -c '
import sys
sys.path.insert(0, "/opt/hermes")
from pathlib import Path
from hermes_cli.env_loader import selected_config_backend_name
print(selected_config_backend_name(Path(sys.argv[1])))
' "${HERMES_HOME}" 2>/dev/null)" || backend=""
  if [ "${backend}" != "remote" ] && [ -n "${backend}" ] && [ -f "${HERMES_HOME}/config.yaml" ]; then
    "${python}" -I "${install_dir}/scripts/docker_config_migrate.py" \
      || echo "[hermes] Warning: docker_config_migrate.py failed; continuing" >&2
  fi

  # 同梱スキルを HERMES_HOME/skills に同期する。既存ツリーへのコピーと更新を行うため、
  # 同期先またはその配下にシンボリックリンクがある場合はスキップする。
  local skills_link="" skills_checked=1
  if hermes_refuse_symlink "${HERMES_HOME}/skills"; then
    skills_link="${HERMES_HOME}/skills"
  elif [ -d "${HERMES_HOME}/skills" ]; then
    # 検査自体が成功し、かつシンボリックリンクが見つからなかった場合のみ同期する
    skills_link="$(find "${HERMES_HOME}/skills" -type l -print -quit)" || skills_checked=0
  fi
  if [ "${skills_checked}" != 1 ]; then
    echo "[hermes] Warning: skipping bundled skills sync (could not check ${HERMES_HOME}/skills for symlinks)" >&2
  elif [ -n "${skills_link}" ]; then
    echo "[hermes] Warning: skipping bundled skills sync (symlink at ${skills_link})" >&2
  elif [ -d "${install_dir}/skills" ]; then
    "${python}" -I "${install_dir}/tools/skills_sync.py" \
      || echo "[hermes] Warning: skills_sync.py failed; continuing" >&2
  fi
}
( prepare_hermes_home ) || echo "[hermes] Warning: HERMES_HOME preparation failed; continuing" >&2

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
