#!/bin/bash
set -euo pipefail

AGENT=agent
AGENT_HOME=/home/agent
CONFIG_DIR="${AGENT_HOME}/.config/yesand"
LOCK_FILE="${CONFIG_DIR}/volume.lock"

fail() { echo "entrypoint: $*" >&2; exit 1; }

# The volume lock is held on file descriptor 9 for the container's lifetime.
# Containers sharing this volume share the machine id, and orcad cannot see
# processes in another container's PID namespace, so its own instance lock
# could take over a live holder. The descriptor survives `setpriv` and the
# final `exec` into Orca.
hold_volume_lock() {
  # Already held on fd 9 (taken in the root stage before re-executing as agent)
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
# Root stage (the image starts the entrypoint as root): map `agent` to PUID /
# PGID, fix ownership on the volumes and drop to `agent`, then come back here as
# `agent`. Only Ubuntu's own commands run here, by absolute path, with a PATH of
# system directories only (nothing on the user-writable PATH runs as root).
# With --init-only (the orca-home-init service) it stops after the ownership
# fix and preparing the shared workspace directory.
#
# Paths are checked before use (no symlinks, same mount as /home/agent) and the
# ownership fix never follows symlinks or crosses into other mounts. A check and
# the following chown are separate commands, so a theoretical race between them
# remains; this is an accepted, documented limitation (basic-design §6.6).
# ------------------------------------------------------------------------------

# valid_id <value>: a positive integer other than 0, at most 4294967294
valid_id() { [[ "$1" =~ ^[1-9][0-9]{0,9}$ ]] && [ "$1" -le 4294967294 ]; }

# same_mount <path>: <path> is on the same mount as /home/agent (the orca-home
# volume), not on a mount of its own such as a bind mount placed below it
mount_of() { /usr/bin/findmnt -n -o TARGET --target "$1" 2>/dev/null || true; }
same_mount() {
  local m
  m="$(mount_of "$1")"
  [ -n "${m}" ] && [ "${m}" = "$(mount_of "${AGENT_HOME}")" ]
}

# safe_dir <path> <uid> <gid>: use <path> as a directory under /home/agent:
# refuse a symlink or a separate mount; create it owned by <uid>:<gid> if missing.
safe_dir() {
  [ -L "$1" ] && fail "refusing to use $1: it is a symlink"
  if [ ! -e "$1" ]; then
    /usr/bin/install -d -o "$2" -g "$3" -m 0755 "$1"
  fi
  [ -d "$1" ] || fail "refusing to use $1: it is not a directory"
  same_mount "$1" || fail "refusing to use $1: it is not on the volume mounted at ${AGENT_HOME}"
}

# free_ids <uid> <gid> <cur_uid> <cur_gid>: take the ids from other accounts.
# Regular login accounts (id >= 1000, e.g. Ubuntu's `ubuntu`) are removed; a
# system account or group blocks the mapping.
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

# reown_tree <dir> <cur_uid> <cur_gid> <uid> <gid>: give entries in <dir> owned
# by an old id to <uid>:<gid>. The old ids are the container's previous `agent`
# ids and the owner of <dir> itself (left by an earlier PUID / PGID or an
# interrupted run); root (0) is never an old id. Symlinks are not followed
# (find -P, chown -h / chgrp -h), other filesystems are skipped (-xdev) and
# mount points below <dir> are pruned. <dir> itself changes last, so an
# interrupted run keeps its old owner and the next start resumes the fix.
reown_tree() {
  local dir="$1" cur_uid="$2" cur_gid="$3" uid="$4" gid="$5" mounts raw mp id
  [ -d "${dir}" ] && [ ! -L "${dir}" ] || return 0
  # findmnt --raw escapes unsafe characters (space, backslash, ...) as \xHH;
  # decode them to get the real path.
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

  # Take the volume lock before touching ownership
  [ -n "$(mount_of "${AGENT_HOME}")" ] || fail "cannot determine the mount of ${AGENT_HOME}"
  safe_dir "${AGENT_HOME}/.config" "${cur_uid}" "${cur_gid}"
  safe_dir "${CONFIG_DIR}" "${cur_uid}" "${cur_gid}"
  [ -L "${LOCK_FILE}" ] && fail "refusing to use ${LOCK_FILE}: it is a symlink"
  [ ! -e "${LOCK_FILE}" ] || [ -f "${LOCK_FILE}" ] || fail "${LOCK_FILE} is not a regular file"
  exec 9>> "${LOCK_FILE}"
  same_mount "${LOCK_FILE}" || fail "refusing to use ${LOCK_FILE}: it is not on the volume mounted at ${AGENT_HOME}"
  if ! /usr/bin/flock -n 9; then
    if [ "${init_only}" = 1 ]; then
      # orca-yesand is running (the workspace directory exists); nothing to do
      echo "orca-home-init: the volume is in use by a running orca-yesand; nothing to do"
      exit 0
    fi
    fail "Another container is using the volume mounted at ${AGENT_HOME}; stop it first."
  fi
  /usr/bin/chown -h "${cur_uid}:${cur_gid}" "${LOCK_FILE}"

  free_ids "${uid}" "${gid}" "${cur_uid}" "${cur_gid}"
  if [ "${uid}" != "${cur_uid}" ] || [ "${gid}" != "${cur_gid}" ]; then
    # Rewrite only the passwd entry (groupmod has already updated its group
    # field): `usermod -u` would also chown the home directory and cross into
    # mounts below it.
    /usr/bin/sed -i -E "s/^${AGENT}:x:[0-9]+:[0-9]+:/${AGENT}:x:${uid}:${gid}:/" /etc/passwd
    [ "$(/usr/bin/id -u "${AGENT}"):$(/usr/bin/id -g "${AGENT}")" = "${uid}:${gid}" ] \
      || fail "could not map ${AGENT} to ${uid}:${gid}"
  fi
  for p in "${AGENT_HOME}" /nix /var/lib/hermes-install-state; do
    reown_tree "${p}" "${cur_uid}" "${cur_gid}" "${uid}" "${gid}"
  done
  /usr/bin/chown -h "${uid}:${gid}" "${LOCK_FILE}"

  # Orca's default workspace directory, shared with the dind sidecar (dind
  # mounts this subpath of the volume, so it must exist before dind starts)
  safe_dir "${AGENT_HOME}/orca" "${uid}" "${gid}"
  safe_dir "${AGENT_HOME}/orca/workspaces" "${uid}" "${gid}"
  [ "${init_only}" = 0 ] || exit 0

  # Drop to agent and run this script again as agent (the lock on fd 9 is kept)
  exec /usr/bin/setpriv --reuid="${AGENT}" --regid="${AGENT}" --init-groups --inh-caps=-all \
    /usr/bin/env PATH="${user_path}" HOME="${AGENT_HOME}" USER="${AGENT}" LOGNAME="${AGENT}" SHELL=/bin/bash \
    "$0" "$@"
}

if [ "${EUID}" = 0 ]; then
  root_stage "$@"
fi
[ "${1:-}" != --init-only ] || fail "--init-only needs the container to start as root"

# ------------------------------------------------------------------------------
# agent stage
# ------------------------------------------------------------------------------
if [ -n "${PUID:-}${PGID:-}" ] && [ "$(/usr/bin/id -u):$(/usr/bin/id -g)" != "${PUID:-$(/usr/bin/id -u)}:${PGID:-$(/usr/bin/id -g)}" ]; then
  fail "PUID / PGID need the container to start as root (do not override the user)"
fi
[ "${HOME}" = "${AGENT_HOME}" ] || fail "HOME must be ${AGENT_HOME}"

INSTANCE_ID_FILE="${CONFIG_DIR}/orca-instance-id"
MACHINE_ID_FILE="${CONFIG_DIR}/machine-id"

mkdir -p "${CONFIG_DIR}"
hold_volume_lock

# Create the machine id once per volume (/etc/machine-id links here). Orca keys
# its instance lock and credential storage to it, so it must not change across
# image rebuilds. Format: 32 lowercase hex digits, not all zero (machine-id(5)).
machine_id="$(cat "${MACHINE_ID_FILE}" 2>/dev/null || true)"
if ! [[ "${machine_id}" =~ ^[0-9a-f]{32}$ ]] || [[ "${machine_id}" =~ ^0+$ ]]; then
  tr -d '-' < /proc/sys/kernel/random/uuid > "${MACHINE_ID_FILE}"
  chmod 0644 "${MACHINE_ID_FILE}"
fi
unset machine_id

# Persist a unique ORCA_INSTANCE_ID per container volume so pairing survives restarts
# without colliding across containers built from the same image.
if [ -z "${ORCA_INSTANCE_ID:-}" ]; then
  if [ -s "${INSTANCE_ID_FILE}" ]; then
    ORCA_INSTANCE_ID="$(cat "${INSTANCE_ID_FILE}")"
  else
    ORCA_INSTANCE_ID="$(cat /proc/sys/kernel/random/uuid)"
    printf '%s\n' "${ORCA_INSTANCE_ID}" > "${INSTANCE_ID_FILE}"
  fi
  export ORCA_INSTANCE_ID
fi
# Prepare HERMES_HOME (Hermes Agent user data on the /home/agent volume).
# The runtime is the read-only /opt/hermes in the image layer; this is the
# subset of the official image's boot hook (docker/stage2-hook.sh) that applies
# to a non-root, non-s6 container: seed directories and first-boot config,
# migrate the config schema and sync bundled skills. Failures are logged and
# do not stop Orca.
#
# Runtime stays in the image: HERMES_INSTALL_STATE_DIR (image ENV) makes every
# Hermes process select the sealed environment shipped in /opt/hermes and
# refuse dependency changes, and HERMES_DISABLE_LAZY_INSTALLS=1 stops on-demand
# installs. The official boot-time dependency refresh (which rebuilds
# environments on the data volume) is not run. Existing volume data is left
# as is.
#
# Python runs from /opt/hermes with -I (isolated mode) so that nothing on the
# writable volume (the working directory, PYTHONPATH, user site-packages) can
# shadow the image's modules.
hermes_refuse_symlink() {
  # Refuse to write through a symlink anywhere between HERMES_HOME and the target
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
  # hermes_seed <dest in HERMES_HOME> <source in /opt/hermes> [mode]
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

  # First-boot config seeding (never overwrites existing files). Secrets files
  # are kept owner-only, including ones that already exist.
  hermes_seed .env .env.example 600
  hermes_seed config.yaml cli-config.yaml.example
  hermes_seed SOUL.md docker/SOUL.md
  if [ -f "${HERMES_HOME}/auth.json" ] && ! hermes_refuse_symlink "${HERMES_HOME}/auth.json"; then
    chmod 600 "${HERMES_HOME}/auth.json"
  fi

  # The install-method stamp lives in /opt/hermes; drop a stale data-dir copy
  if [ -f "${HERMES_HOME}/.install_method" ] && [ "$(tr -d '[:space:]' < "${HERMES_HOME}/.install_method")" = "docker" ]; then
    rm -f "${HERMES_HOME}/.install_method"
  fi

  # Config schema migration after an image upgrade (skipped for remote config).
  # It reads and rewrites config.yaml and .env and writes backups/config, so it
  # is skipped when any of those paths goes through a symlink.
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

  # Sync bundled skills into HERMES_HOME/skills. It copies into and updates the
  # existing tree, so it is skipped when the destination or anything under it
  # is a symlink.
  local skills_link="" skills_checked=1
  if hermes_refuse_symlink "${HERMES_HOME}/skills"; then
    skills_link="${HERMES_HOME}/skills"
  elif [ -d "${HERMES_HOME}/skills" ]; then
    # Sync only when the check itself succeeded and found no symlink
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

# Optionally initialize the yesand operational definition directory on first boot
if [ "${YESAND_AUTO_INIT:-0}" = "1" ]; then
  YESAND_TARGET_DIR="${YESAND_DIR:-${HOME}/yesand-config}"
  if [ ! -f "${YESAND_TARGET_DIR}/config.yaml" ]; then
    echo "Initializing yesand definition directory at ${YESAND_TARGET_DIR}..."
    yesand init "${YESAND_TARGET_DIR}"
  fi
fi

# Start virtual X framebuffer for headless Electron (Orca). /tmp is shared with
# the dind sidecar and outlives this container, so a lock left by an earlier
# run would stop Xvfb from starting.
rm -f /tmp/.X99-lock /tmp/.X11-unix/X99
Xvfb :99 -screen 0 1024x768x24 -nolisten tcp >/dev/null 2>&1 &
export DISPLAY=:99

PORT="${ORCA_PORT:-6768}"
BIND="${ORCA_BIND:-0.0.0.0}"
PAIRING_ADDRESS="${ORCA_PAIRING_ADDRESS:-127.0.0.1}"

echo "Starting Orca remote server (port=${PORT}, bind=${BIND}, pairing-address=${PAIRING_ADDRESS}, instance=${ORCA_INSTANCE_ID})"

# Official Linux form: `orca-ide serve` (/usr/bin/orca-ide from the .deb).
# The Electron sandbox is disabled through ELECTRON_DISABLE_SANDBOX=1 (image ENV).
exec /usr/bin/orca-ide serve \
  --port "${PORT}" \
  --bind "${BIND}" \
  --pairing-address "${PAIRING_ADDRESS}" \
  "$@"
