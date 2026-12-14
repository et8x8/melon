# Gitea アドオン

`dind` とネットワーク名前空間を共有して Gitea を動かすアドオンです。データは `gitea_data`、設定は `gitea_config` ボリュームに永続化されます。SSH での Git 操作は無効になっており、HTTP で利用します。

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

### ホストへ公開する（任意）

既定では Gitea のポートはホストへ公開しません。ホストのブラウザから使う場合は、同じ `compose.override.yaml` の `services:` 配下にある以下のコメントを外します。

```yaml
  dind:
    ports:
      - "127.0.0.1:3000:3000"
```

`GITEA_PORT` を変更した場合は、この例のポート番号も同じ値に手で合わせてください（`addons/gitea/.env` の値は `compose.override.yaml` には反映されません）。

Orca のポートをホストへ公開しない設定（`ports: !reset []`）と併用する場合は、`dind:` のキーを 2 つ書かず、次の 1 つにまとめてください。

```yaml
  dind:
    ports: !override
      - "127.0.0.1:3000:3000"
```

## 2. 起動する

設定後、起動します。

```bash
docker compose up -d --wait
```

接続先 URL は以下のとおりです（`GITEA_PORT` を変更した場合は `3000` をその値に読み替えてください）。

- `app` 内から: `http://localhost:3000/`
- ホストへ公開した場合（ホストのブラウザから）: `http://localhost:3000/`
- Tailscale アドオン併用時: `http://<Tailscale IP>:3000/`（Tailscale IP の確認方法は [addons/tailscale/README.md](../tailscale/README.md) を参照）

## 3. 初期設定する

初回アクセス時に初期設定画面が表示されます。初期設定を完了するまでは、接続できる人なら誰でも設定と管理者アカウントの作成ができてしまうため、起動後すぐに完了させてください。

画面で利用者が決める項目は次の 3 つです。それ以外は初期値のままで問題ありません。

- **ベース URL（`Gitea Website URL`）**: 普段アクセスする URL を指定します。
- **セルフ登録の無効化（`Only administrators can create user accounts (no self-registration)`）**: 既定では、接続できる人は誰でも自分でアカウントを作成できます。不要な場合はチェックを入れて無効にします。
- **管理者アカウント（`管理者アカウントの設定` / 英語 UI では `Administrator Account Settings`）**: 管理者ユーザー名・メールアドレス・パスワードを設定します。

`HTTP Server Port` には `GITEA_PORT` の値が入っているため変更しないでください（起動のたびに `GITEA_PORT` の値で上書きされます）。

後からポートや URL を変更した場合は、コンテナ内の `/etc/gitea/app.ini` で `[server]` セクションの `ROOT_URL` を新しい URL に書き換え、再起動して反映します。

```bash
docker compose exec gitea vi /etc/gitea/app.ini
docker compose restart gitea
```

## 4. 無効化する

アドオンを無効化する場合は、リポジトリルートの `compose.override.yaml` で `include:` 配下の該当行（通常のホストへ公開する例のコメントを外した場合はその行も）をコメントアウトします。

Orca のポートをホストへ公開しない設定と `ports: !override` で併用していた場合は、`dind:` ごとコメントアウトすると Orca のポートが再びホストへ公開されてしまうため、コメントアウトする代わりに次の設定へ戻してください。

```yaml
  dind:
    ports: !reset []
```

変更後、`--remove-orphans` を付けて実行し、既存のアドオンコンテナも停止・削除します。

```bash
docker compose up -d --wait --remove-orphans
```

`gitea_data` と `gitea_config` ボリュームは残るため、再度有効化すれば続きから使えます。
