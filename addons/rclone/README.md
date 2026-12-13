# rclone アドオン

rclone のイメージと設定ボリューム `rclone_config` を提供し、クラウドストレージへのコピーなどを手動で行うほか、他のアドオンがそれぞれ自分の rclone コンテナを動かすための共通の土台にもなるアドオンです。`rclone` サービスは `profiles` により `docker compose up` では起動せず、`docker compose run` で必要なときだけ動かします。クラウドをディレクトリとしてマウントする機能は提供しません。

以下のコマンドはすべてリポジトリルートで実行します。

## 1. 有効化する

リポジトリルートの `compose.override.yaml` で、`include:` の見出し行と `addons/rclone/rclone.yaml` の行のコメントを外します。

```yaml
include:
  - addons/rclone/rclone.yaml
```

## 2. 初期設定する（1 回）

次のコマンドで対話メニューを開き、リモートを作成します。

```bash
docker compose run --rm rclone config
```

次の 2 つのリモートを順に作成します。

1. 保存先クラウドのリモート（名前は任意）
2. 1 で作成したリモートを対象とする `crypt` リモート（名前は `crypt` 固定。他のアドオンもこの名前を使います）

設定は `rclone_config` ボリュームに保存されます。`crypt` のパスワード（任意で設定するソルト用の第 2 パスワード `password2` を設定した場合はそれも）は設定ボリュームを失った際の復号に必要なため、別途控えておいてください。

## 3. 手動で使う

`docker compose run --rm rclone` に続けて rclone のサブコマンドを実行します。保存先は `crypt:storage/` 以下に揃えます。

```bash
docker compose run --rm rclone lsl crypt:storage
```

この一覧コマンドは、まだ何も保存していない状態ではディレクトリが無いというエラーになります。

## 4. 他のアドオンから使う（アドオン作成者向け）

他のアドオンの YAML には次のように記述します。`<サービス名>`、`<アドオン名>`、`<データのボリューム名>` はアドオンごとに置き換えてください。

```yaml
services:
  <サービス名>:
    extends:
      file: ../rclone/rclone.yaml
      service: rclone
    profiles: !reset []
    command: copy /data crypt:storage/<アドオン名>
    volumes:
      - <データのボリューム名>:/data:ro

volumes:
  <データのボリューム名>:
  rclone_config:
```

- `extends` でイメージのバージョンと設定ボリュームを引き継ぎます。`profiles: !reset []` は `docker compose up` で起動するために必要です。例の `command` は 1 回実行して終了するため、定期実行する場合はアドオン側で `command` を用意してください。
- トップレベルの `volumes:` には `rclone_config` も記述します。
- 保存先はアドオンごとに `crypt:storage/<アドオン名>` に分けます。
- 利用側のアドオンは、初期設定と手動操作に `rclone` サービスを使うため、自分の README に「rclone アドオンも有効にして初期設定を済ませる」と明記してください。

## 5. 無効化する

リポジトリルートの `compose.override.yaml` で、`include:` 配下の `addons/rclone/rclone.yaml` をコメントアウトし、`--remove-orphans` を付けて実行します。

```bash
docker compose up -d --wait --remove-orphans
```

設定ボリューム（`rclone_config`）は残ります。設定も削除する場合は次を実行します（`melon` はプロジェクト名）。

```bash
docker volume rm melon_rclone_config
```

なお、rclone を引き継ぐアドオンを有効にした状態で `docker compose down -v` を実行すると、`rclone_config` も削除されます（rclone アドオンだけが有効な場合は残ります）。
