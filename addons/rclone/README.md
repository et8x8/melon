# rclone アドオン

rclone リモート `crypt` の `storage` ディレクトリ（`crypt:storage`）を NFS で提供する `rclone` サービスと、それをコンテナの起動時にマウントするスクリプトのアドオンです。`app` では `/mnt/storage/app`（実体は `crypt:storage/app`）を普通のディレクトリとして読み書きできます。他のアドオンも自分用のディレクトリで同じように使えます。

以下のコマンドはすべてリポジトリルートで実行します。

## 1. 有効化する

リポジトリルートの `compose.override.yaml` で、`include:` の見出し行と `addons/rclone/rclone.yaml` の行、`services.app` の `extends` の 3 行と `entrypoint` の行のコメントを外します。

```yaml
include:
  - addons/rclone/rclone.yaml

services:
  app:
    extends:
      file: addons/rclone/client.yaml
      service: client
    entrypoint: [mount-storage.sh, app, melon-entrypoint.sh]
```

この設定により `app` コンテナにはマウントのための `SYS_ADMIN` 権限が付与され、AppArmor の制限が外れます。`melon` ユーザーで動くプロセスはこの権限を持ちません。

## 2. 初期設定する（起動前に 1 回）

初回起動前に 1 回だけ、一時コンテナで rclone のリモートを作成します。

```bash
docker compose run --rm rclone config
```

次の 2 つのリモートを順に作成します。

1. 保存先クラウドのリモート（名前は任意）
2. 1 で作成したリモートを対象とする `crypt` リモート（名前は `crypt` 固定）

設定は `rclone_config` ボリュームに保存されます。`crypt` のパスワードと、任意で設定した場合は第 2 パスワード（`password2`）も、設定ボリュームを失った際の復号に必要なため別途控えておいてください。

## 3. 起動して確認する

起動します。

```bash
docker compose up -d --wait
```

マウントされたことを確認します。

```bash
docker compose exec -u melon app ls -la /mnt/storage/app
```

`docker compose logs app` に `mount-storage: mounted /mnt/storage/app` と出ていればマウント済みです。

## 4. 動作

- Docker やホストの再起動後も自動でマウントし直します。
- `rclone` が動いていないときも `app` は起動し、使えるようになるまでマウントを再試行します。マウントされるまで `/mnt/storage/app` は読み取り専用の空ディレクトリに見え、`root` を含めどのユーザーからも書き込めません（書き込みはエラーになります）。この間 `docker compose up --wait` は `rclone` が unhealthy のためエラーになるので、`docker compose logs rclone` を確認してください。
- `docker compose` で `rclone` を再起動したり設定変更で作り直したりすると、`app` も再起動されます。
- ファイルの所有者は `PUID` / `PGID`（既定 `1001`）です。
- 書き込んだファイルは `rclone_cache` ボリュームに置かれたあと、非同期でクラウドへ送られます。未転送のまま停止した分は次回の起動後に送られますが、送信前に `docker compose down -v` などで `rclone_cache` を削除すると失われます。

## 5. 他のアドオンから使う（アドオン作成者向け）

他のアドオンの YAML には次のように記述します。`<サービス名>`、`<アドオン名>`、`<元の entrypoint>`、`<元の command>` はアドオンごとに置き換えてください。

```yaml
services:
  <サービス名>:
    extends:
      file: ../rclone/client.yaml
      service: client
    entrypoint: [sh, /usr/local/bin/mount-storage.sh, <アドオン名>, <元の entrypoint>]
    command: <元の command>
    restart: unless-stopped
```

- `crypt:storage/<アドオン名>` が `/mnt/storage/<アドオン名>` にマウントされます。ディレクトリは自動で作られます。
- `restart: unless-stopped` は Docker の再起動後に自動で復帰させるために必要です（`client.yaml` には含まれません）。
- `entrypoint` を上書きするとイメージの `command` は引き継がれないため、必要なら `command` も書きます。
- 元の処理はマウントの完了を待たずに始まります。起動直後からストレージに書き込む処理は、`grep -q " /mnt/storage/<アドオン名> nfs " /proc/mounts` が成功するまで待ってから書き込んでください。
- スクリプトは `root` で実行する必要があります。既定のユーザーが `root` でないイメージでは `user: root` で起動し、マウント後の処理を元のユーザーで動かします。
- イメージに `sh`・`mount`・`umount`・`mountpoint`・`getent`・`awk` が必要です。
- コンテナは default ネットワークにつながっている（名前 `rclone` を解決できる）必要があります。`network_mode: "service:dind"` でも構いません。
- 利用者は `compose.override.yaml` の `include:` に rclone アドオンも並べる必要があります。足りないと `docker compose config` がエラーになります。利用側アドオンの README に明記してください。

### 注意

NFS には認証が無く、同じ Compose ネットワークのコンテナ（`app` から起動した内側コンテナも含む）は、マウントしていない他のアドオンのディレクトリにもネットワーク経由で到達できます。ホストへはポートを公開していません。

## 6. 無効化する

リポジトリルートの `compose.override.yaml` で、`include:` 配下の `addons/rclone/rclone.yaml` と、`services.app` の `extends`・`entrypoint` の行をコメントアウトし、`--remove-orphans` を付けて実行します。

```bash
docker compose up -d --wait --remove-orphans
```

`rclone_config` と `rclone_cache` は残ります。削除する場合は次を実行します（`melon` はプロジェクト名）。未転送のファイルと `crypt` のパスワードを確認してから行ってください。

```bash
docker volume rm melon_rclone_config melon_rclone_cache
```
