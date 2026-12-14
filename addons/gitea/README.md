# Gitea アドオン

`dind` とネットワーク名前空間を共有して Gitea を動かすアドオンです。データは `gitea_data`、設定は `gitea_config` ボリュームに永続化されます。SSH での Git 操作は既定で無効ですが、環境変数で有効化できます。

以下のコマンドはすべてリポジトリルートで実行します。

## 1. 有効化する

リポジトリルートの `compose.override.yaml` で、`include:` の見出し行と `addons/gitea/gitea.yaml` のコメントを外します。

```yaml
include:
  - addons/gitea/gitea.yaml
```

### ポートを変更する（任意）

待受ポートの既定値は `3000` です。`app` 内の開発サーバーや、内側コンテナが公開するポートと重なると後から起動した側が失敗するため、重なる場合は別のポート番号に変更してください。

テンプレートをコピーして `addons/gitea/.env` を作成し、`GITEA_PORT` の行のコメントを外して設定します（リポジトリルートの `.env` でも指定でき、両方にある場合はルートの `.env` が優先されます）。

```bash
cp addons/gitea/env.example addons/gitea/.env
```

```dotenv
GITEA_PORT=3001
```

### SSH を有効にする（任意）

既定では SSH での Git 操作は無効です。有効にする場合は、`addons/gitea/.env`（またはリポジトリルートの `.env`）で次の環境変数を設定します。

- `GITEA_DISABLE_SSH`（既定 `true`）: `false` にすると Gitea への SSH 接続が有効になります。
- `GITEA_SSH_PORT`（既定 `2222`）: SSH の待受ポートです。SSH の clone URL に表示されるポートも同じ値になります。`app` 内や他のコンテナとポートが重なる場合は別のポート番号に変更してください。
- `GITEA_SSH_DOMAIN`（既定 `localhost`）: SSH の clone URL に表示されるホスト名です。Tailscale 経由など `localhost` 以外から使う場合は、接続先のホスト名または IP アドレスを指定してください。

```dotenv
GITEA_DISABLE_SSH=false
# ポートが重なる場合のみ変更
# GITEA_SSH_PORT=2223
# localhost 以外から使う場合のみ変更
# GITEA_SSH_DOMAIN=<接続先ホスト名または IP>
```

SSH の待受は初期設定の完了後に始まります。SSH 無効のまま初期設定を終えた後でも、これらの変数を変更して `docker compose up -d --wait` を実行すれば有効になります（3 つの設定値は起動のたびに `/etc/gitea/app.ini` へ上書きされます）。

### ホストへ公開する（任意）

既定では Gitea のポートはホストへ公開しません。ホストから使う場合は、同じ `compose.override.yaml` の `services:` 配下にある `dind:` のポート追加公開例のコメントを外し、公開するポートを書いてください。公開するポートは `GITEA_PORT`（既定 `3000`）と、SSH を有効にしている場合は `GITEA_SSH_PORT`（既定 `2222`）です。ホスト側とコンテナ側は同じポート番号にしてください。

```yaml
  dind:
    ports:
      - "127.0.0.1:3000:3000"
      # SSH を有効にした場合のみ追加
      # - "127.0.0.1:2222:2222"
```

`GITEA_PORT` や `GITEA_SSH_PORT` を変更した場合は、ここのポート番号も同じ値に手で合わせてください（`addons/gitea/.env` の値は `compose.override.yaml` には反映されません）。

Orca のポートをホストへ公開しない設定（`ports: !reset []`）と併用する場合は、`dind:` や `ports:` を 2 つ書かず、`ports: !override` で 1 つにまとめてください。

```yaml
  dind:
    ports: !override
      - "127.0.0.1:3000:3000"
      # SSH を有効にした場合のみ追加
      # - "127.0.0.1:2222:2222"
```

## 2. 起動する

設定後、起動します。

```bash
docker compose up -d --wait
```

HTTP の接続先 URL は以下のとおりです（`GITEA_PORT` を変更した場合は `3000` をその値に読み替えてください）。

- `app` 内から: `http://localhost:3000/`
- ホストへ公開した場合（ホストのブラウザから）: `http://localhost:3000/`
- Tailscale アドオン併用時: `http://<Tailscale IP>:3000/`（Tailscale IP の確認方法は [addons/tailscale/README.md](../tailscale/README.md) を参照）

SSH を有効にした場合の接続先は以下のとおりです（初期設定の完了後から接続できます。`GITEA_SSH_PORT` を変更した場合は `2222` をその値に読み替えてください）。

- `app` 内から、またはホストへ公開した場合: `ssh://git@localhost:2222/<ユーザー>/<リポジトリ>.git`
- Tailscale アドオン併用時: `ssh://git@<Tailscale IP>:2222/<ユーザー>/<リポジトリ>.git`（`GITEA_SSH_DOMAIN` に `<Tailscale IP>` を設定すると、画面に表示される clone URL も同じ値になります）

## 3. 初期設定する

初回アクセス時に初期設定画面が表示されます。初期設定を完了するまでは、接続できる人なら誰でも設定と管理者アカウントの作成ができてしまうため、起動後すぐに完了させてください。

画面で利用者が決める項目は次の 3 つです。それ以外は初期値のままで問題ありません。

- **ベース URL（`Gitea Website URL`）**: 普段アクセスする URL を指定します。
- **セルフ登録の無効化（`Only administrators can create user accounts (no self-registration)`）**: 既定では、接続できる人は誰でも自分でアカウントを作成できます。不要な場合はチェックを入れて無効にします。
- **管理者アカウント（`管理者アカウントの設定` / 英語 UI では `Administrator Account Settings`）**: 管理者ユーザー名・メールアドレス・パスワードを設定します。

`HTTP Server Port` には `GITEA_PORT` の値、`SSH Server Port` には `GITEA_SSH_PORT` の値が入っているため、どちらも変更しないでください（`GITEA_PORT`・`GITEA_DISABLE_SSH`・`GITEA_SSH_PORT`・`GITEA_SSH_DOMAIN` の値は起動のたびに `/etc/gitea/app.ini` へ上書きされます）。

後から HTTP ポートやアクセス URL を変更した場合は、コンテナ内の `/etc/gitea/app.ini` で `[server]` セクションの `ROOT_URL` を新しい URL に書き換え、再起動して反映します（SSH の設定は環境変数で変更し、ホストへ公開している場合は `compose.override.yaml` の公開ポートも合わせてから `docker compose up -d --wait` を実行します）。

```bash
docker compose exec gitea vi /etc/gitea/app.ini
docker compose restart gitea
```

## 4. 無効化する

アドオンを無効化する場合は、リポジトリルートの `compose.override.yaml` で `include:` 配下の該当行をコメントアウトします。ホストへ公開するポートを追加していた場合は、Gitea 用のポート行も削除またはコメントアウトしてください（他に追加ポートがなければ `dind:` ごとコメントアウトします）。

Orca のポートをホストへ公開しない設定と `ports: !override` で併用していた場合は、`dind:` ごとコメントアウトすると Orca のポートが再びホストへ公開されてしまうため、Gitea 用のポート行だけを削除するか、他に公開するポートがなければ次の設定へ戻してください。

```yaml
  dind:
    ports: !reset []
```

変更後、`--remove-orphans` を付けて実行し、既存のアドオンコンテナも停止・削除します。

```bash
docker compose up -d --wait --remove-orphans
```

`gitea_data` と `gitea_config` ボリュームは残るため、再度有効化すれば続きから使えます。
