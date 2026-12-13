#!/bin/sh
# rclone の NFS ストレージから指定したサブディレクトリだけを /mnt/storage/<ディレクトリ名> にマウントし、元の起動コマンドを実行する。
# 使い方: mount-storage.sh <ストレージ内のディレクトリ名> <元の起動コマンド...>
# rclone が準備できるまでバックグラウンドでマウントを再試行する。
name="$1"
shift
target="/mnt/storage/${name}"
staging=/run/rclone-storage

mount_storage() {
  if mountpoint -q "${staging}/root"; then
    umount -l "${staging}/root" || return 1
  fi
  ip="$(getent hosts rclone | awk 'NR == 1 { print $1 }')"
  [ -n "${ip}" ] || return 1
  opts=port=2049,mountport=2049,vers=3,tcp,nolock,soft
  mount -t nfs -o "${opts},addr=${ip}" "${ip}:/" "${staging}/root" 2>/dev/null \
    || mount -t nfs -o "${opts}" "${ip}:/" "${staging}/root" || return 1
  # ルート全体ではなく、このコンテナ用のサブディレクトリだけをマウントして見せる
  mkdir -p "${staging}/root/${name}" && mount --bind "${staging}/root/${name}" "${target}"
}

mkdir -p "${target}" "${staging}"
chmod 0700 "${staging}"
mkdir -p "${staging}/root"
# マウントが終わるまで、root を含めて手元のディレクトリに書き込めないようにする
mount -t tmpfs -o ro,size=4k,mode=0755 tmpfs "${target}" || exit 1
(
  last=none
  until error="$(mount_storage 2>&1)"; do
    [ "${error}" = "${last}" ] || echo "mount-storage: waiting for rclone: ${error:-name not found}" >&2
    last="${error}"
    sleep 2
  done
  echo "mount-storage: mounted ${target}" >&2
  until umount -l "${staging}/root"; do sleep 2; done
) &

exec "$@"
