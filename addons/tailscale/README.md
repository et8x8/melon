# Tailscale アドオン

`dind` とネットワーク名前空間を共有して Tailscale を動かすアドオンです。認証状態は `tailscale_state` ボリュームに永続化されます。

以下のコマンドはすべてリポジトリルートで実行します。

## 1. 有効化する

リポジトリルートの `compose.override.yaml` で、`include:` の見出し行と `addons/tailscale/tailscale.yaml` のコメントを外します。

```yaml
include:
  - addons/tailscale/tailscale.yaml
```

任意で、Tailscale 経由だけで接続しホスト側へ Orca のポートを公開しない場合は、同じ `compose.override.yaml` の `services:` 配下にある以下のコメントも外します。

```yaml
  dind:
    ports: !reset []
```

## 2. 認証して起動する

初回起動時の認証方法は次の 2 通りです。一度認証すると状態が `tailscale_state` ボリュームに保存されるため、次回以降の起動では再認証不要です。

### 方法 A: 認証キー（`TS_AUTHKEY`）を使う

テンプレートをコピーして `addons/tailscale/.env` を作成し、`TS_AUTHKEY` の行のコメントを外して認証キーを設定します（リポジトリルートの `.env` でも指定でき、両方にある場合はルートの `.env` が優先されます）。

```bash
cp addons/tailscale/env.example addons/tailscale/.env
```

```dotenv
TS_AUTHKEY=<認証キー>
```

設定後、起動します。

```bash
docker compose up -d --wait
```

### 方法 B: 認証キーを使わずブラウザで認証する

`TS_AUTHKEY` を設定せずに、一時コンテナで認証します。通常の `tailscale` コンテナが起動している場合は、同じ状態ボリュームを同時に使わないよう先に停止してください。

```bash
docker compose stop tailscale
```

一時コンテナを起動して認証用 URL を表示します（`TS_BOOT_TIMEOUT` の既定は 60 秒のため、余裕を持って 5 分に延ばしています）。

```bash
docker compose run --rm -e TS_BOOT_TIMEOUT=5m tailscale
```

一時コンテナの起動から 5 分以内に、端末に表示された URL（`https://login.tailscale.com/a/...`）をブラウザで開いて Tailscale アカウントでのログインまで完了させます。ログに `Startup complete, waiting for shutdown signal` と表示されたら `Ctrl+C` で一時コンテナを終了します（一時コンテナは `--rm` により自動削除され、認証状態は `tailscale_state` ボリュームに保存されます）。

その後、通常どおり起動します。

```bash
docker compose up -d --wait
```

## 3. Tailscale 経由で接続する（`ORCA_PAIRING_ADDRESS` の設定）

別端末から Tailscale 経由で接続する場合、`ORCA_PAIRING_ADDRESS` が既定の `127.0.0.1` のままだと、別端末の Orca が自分自身に接続しようとするペアリング URL になってしまいます。認証後、アドオンの Tailscale IP を確認します。

```bash
docker compose exec tailscale tailscale ip -4
```

確認した IP をリポジトリルートの `.env` の `ORCA_PAIRING_ADDRESS` に設定し、再度 `docker compose up -d --wait` を実行して反映します。

```dotenv
ORCA_PAIRING_ADDRESS=<Tailscale IP>
```

```bash
docker compose up -d --wait
```

## 4. 無効化する

アドオンを無効化する場合は、リポジトリルートの `compose.override.yaml` で `include:` 配下の該当行をコメントアウトしたうえで `--remove-orphans` を付けて実行し、既存のアドオンコンテナも停止・削除します（ホスト側へのポート公開を戻す場合は、`dind:` と `ports: !reset []` の行もコメントアウトし直してください）。

```bash
docker compose up -d --wait --remove-orphans
```
