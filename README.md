# melon

Orca リモートサーバー（`orca-ide serve`）と AI エージェント CLI・開発ツール・Docker in Docker（DinD）をまとめた Docker Compose 環境です。

ローカルの Orca クライアント（デスクトップ／モバイル）からペアリング接続し、ホスト環境から隔離されたコンテナ内で開発作業や `docker` 操作を行えます。

## 同梱ツール

`app` コンテナ（Ubuntu 26.04 ベース、`amd64` / `arm64` 対応、既定タイムゾーンは UTC）には以下のツールが入っています。

- **Orca**: リモートサーバー（`orca-ide serve`）
- **AI エージェント CLI**: Claude Code（`claude`）、Codex CLI（`codex`）、Antigravity CLI（`agy`）、OpenCode（`opencode` / `opencode2`）
- **コンテナ**: Docker CLI（Buildx / Compose プラグイン付き）。バックエンドは公式 `docker:dind` サイドカー
- **開発ツール**: Git、`gh`（GitHub CLI）、`devbox`（Nix 込み）、Node.js / npm、Python 3、`ripgrep`（`rg`）、`jq`、`tmux`、`ffmpeg`、`cmake`、`build-essential` ほか

## 前提条件

- Docker および Docker Compose v2（`docker compose`）が動作する環境
  - `dind` サイドカーが特権コンテナ（`privileged: true`）で動作するため、特権コンテナを許可する Docker 環境が必要です
- 接続元のローカル Orca クライアント

## 構成

`compose.yaml` は以下のサービスとボリュームで構成されます。コンテナ名・ボリューム名の接頭辞 `melon` は Compose のプロジェクト名で、`-p` で別のプロジェクト名を指定するとその名前に置き換わります（[複数環境の並列起動](#複数環境の並列起動) を参照）。

| サービス | コンテナ名 | 役割 |
|---|---|---|
| `app` | `melon-app-1` | Orca サーバー・AI エージェント CLI・開発ツールを実行するメインのコンテナ |
| `app-init` | `melon-app-init-1` | 起動時に一度だけ動いて終わる初期化（`/home/melon` と `/nix` の所有権の調整、`dind` と共有するワークスペースの用意） |
| `dind` | `melon-dind-1` | `app` 内の `docker` コマンドの接続先となる Docker デーモン（公式 `docker:dind` イメージ） |
| `dind-prune` | `melon-dind-prune-1` | `dind` の停止中コンテナ・未使用ネットワーク・未使用イメージ（タグ付き含む）・ビルドキャッシュのうち、作成・登録・最終使用から `DIND_PRUNE_UNTIL` を超えたものを起動時および `DIND_PRUNE_INTERVAL` ごとに定期削除するコンテナ（ボリュームは対象外） |
| `rclone` | `melon-rclone-1` | クラウドストレージを NFS で `app` に提供する（既定では起動しない。[クラウドストレージ](#クラウドストレージ) を参照） |

| ボリューム | 実際のボリューム名 | 内容 |
|---|---|---|
| `home` | `melon_home` | `app` の `/home/melon`（Orca の状態・ペアリング情報・各 CLI の認証情報・ワークスペース） |
| `nix` | `melon_nix` | `app` の `/nix`（`devbox` が取得する Nix ストア） |
| `dind_certs_ca` | `melon_dind_certs_ca` | `dind` が生成する TLS の CA |
| `dind_certs_client` | `melon_dind_certs_client` | `dind` が生成する TLS のクライアント証明書 |
| `dind_data` | `melon_dind_data` | `dind` のイメージ・ビルドキャッシュ・コンテナ |
| `docker_shared_tmp` | `melon_docker_shared_tmp` | `app` と `dind` が共有する `/tmp`（メモリ上の `tmpfs`） |
| `rclone_config` | `melon_rclone_config` | `rclone` のリモート設定 |
| `rclone_cache` | `melon_rclone_cache` | `rclone` のキャッシュ（クラウドへ未転送のファイルを含む） |

## クイックスタート

### 1. ビルドと起動

リポジトリルートで以下を実行します。

```bash
ORCA_PAIRING_ADDRESS=127.0.0.1 docker compose up --build -d --wait
```

`ORCA_PAIRING_ADDRESS` には、ローカルの Orca クライアントからこのホストへ到達できるアドレスを指定します。

| 接続元の範囲 | `ORCA_PAIRING_ADDRESS` の指定例 | `ORCA_BIND_ADDRESS` の指定例（ホスト側の公開アドレス） |
|---|---|---|
| 同じマシン内からのみ接続 | `127.0.0.1`（既定値） | `127.0.0.1`（既定値・指定不要） |
| 同じ LAN 内の別端末からも接続 | ホストの LAN IP、または macOS なら `$(scutil --get LocalHostName).local` | ホストの LAN IP、または `0.0.0.0` |

- 既定の待受ポートはローカルの Orca デスクトップ（`6768`）と競合しないよう **`6769`** で、既定ではホストの `127.0.0.1` のみに公開されます（ポート番号は `ORCA_PORT`、公開アドレスは `ORCA_BIND_ADDRESS` で変更可能）。
- 別端末から接続する場合は、起動時に `ORCA_BIND_ADDRESS` も併せて指定してください（例: `ORCA_BIND_ADDRESS=<LAN IP> ORCA_PAIRING_ADDRESS=<LAN IP> docker compose up -d --wait`）。
- 初期化サービス（`app-init`）と `dind` サイドカーの起動完了まで待機するため、`app` 単体ではなく全サービスを対象に起動してください。

### 2. Orca クライアントからペアリング接続

ログに表示されるペアリング URL／コードを確認します。

```bash
docker compose logs -f app
```

ローカルの Orca クライアントで **Add remote host → Remote server** を開き、表示されたペアリング URL／コードを入力して接続します。

ペアリング情報や資格情報は永続ボリューム（`home`）に保存されるため、コンテナの再起動やイメージの再ビルド後も維持されます。

### 3. Orca Mobile からの接続

ログに出るペアリング URL はデスクトップ用で、Orca Mobile では使えません。また、このサーバーにつないだクライアントの設定画面（Settings → Mobile）からモバイル用リンクを作ろうとすると、「WebSocketトランスポートが実行されていません」と表示されて作れません。

モバイル用のリンクは、起動中のサーバーに対してホストから次のコマンドで作ります（サーバーの再起動は不要です）。`--address` にはスマートフォンから到達できるアドレスを指定します。`127.0.0.1` は使えないため、Tailscale MagicDNS 名などを指定してください。

```bash
docker compose exec -u melon app orca-ide pair --mobile --address <ホスト名>.<tailnet>.ts.net
```

表示された QR コードを Orca Mobile の **Pair** から読み取るか、リンクを貼り付けて接続します。ペアリング済みの端末とリンクの一覧は `docker compose exec -u melon app orca-ide pair devices` で確認できます。

## 初回セットアップ（Git・認証）

Git 設定や各 CLI の認証情報は永続ボリューム `/home/melon` に保存されるため、一度設定すればコンテナを作り直しても引き継がれます。

### Git / GitHub CLI の設定

ホスト側で既に `git` と `gh` を設定している場合は、以下で設定と認証トークンをコンテナへ引き継げます。

```bash
# ホストの git user.name / user.email をコピー
docker compose exec -u melon app bash -c "
  git config --global user.name \"$(git config --global user.name)\"
  git config --global user.email \"$(git config --global user.email)\"
"

# ホストの gh 認証トークンを引き渡し、git の認証ヘルパーを設定
gh auth token | docker compose exec -T -u melon app gh auth login --with-token
docker compose exec -u melon app gh auth setup-git
docker compose exec -u melon app gh auth status
```

権限を特定リポジトリに絞りたい場合は、`gh auth token` の代わりに GitHub の Fine-Grained PAT を `gh auth login --with-token` へ渡してください。

### AI エージェント CLI の認証

OAuth / ログイン方式を使う場合は、コンテナ内に `melon` ユーザーで入り、利用する CLI でログインします。

```bash
docker compose exec -u melon app bash
```

```bash
claude login
codex login
agy auth login
opencode auth login
```

API キー方式で使う場合は、起動時の環境変数 `ANTHROPIC_API_KEY` / `OPENAI_API_KEY` / `GH_TOKEN` でホストから渡すこともできます。OpenCode でもプロバイダーの API キーを `opencode auth login` で登録するか、環境変数（`ANTHROPIC_API_KEY` / `OPENAI_API_KEY` など）で指定して利用できます。

## 設定（環境変数）

`compose.yaml` で変更できる環境変数は以下のとおりです。リポジトリルートの `env.example` を `.env` にコピーして、変更したい項目を設定して使うこともできます。起動時にシェルで指定した環境変数（例: クイックスタートの `ORCA_PAIRING_ADDRESS=127.0.0.1 docker compose up ...`）は、`.env` の値より優先されます。

| 環境変数 | 既定値 | 説明 |
|---|---|---|
| `ORCA_PAIRING_ADDRESS` | `127.0.0.1` | ペアリング URL に埋め込む接続先アドレス |
| `ORCA_BIND_ADDRESS` | `127.0.0.1` | ホスト側で Orca サーバーのポートを公開するバインドアドレス（コンテナ内の待受アドレスを決める `ORCA_BIND` とは別物）。別端末から接続する場合は特定の IP または `0.0.0.0` を指定 |
| `ORCA_PORT` | `6769` | ホストへ公開する Orca サーバーのポート番号 |
| `PUID` / `PGID` | 未指定時は `1001` / `1001` | コンテナ内ユーザー `melon` の UID / GID（`0` は指定不可）。ホストのディレクトリを追加マウントする際などに指定（例: `PUID=$(id -u) PGID=$(id -g)`） |
| `TZ` | `UTC` | `app` コンテナのタイムゾーン（例: `Asia/Tokyo`）。詳細は下の「[タイムゾーン](#タイムゾーン)」を参照 |
| `DIND_PRUNE_UNTIL` | `168h` | `dind-prune` が削除対象とする経過時間のしきい値。`24h`、`1h30m` のように時間・分・秒で指定する（`d`（日）は不可）。起点は、停止中コンテナ・未使用ネットワークが作成時刻（停止時刻や未使用になった時刻ではないため、作成からしきい値を過ぎたコンテナは停止直後でも次回実行で削除される）、未使用イメージ（タグ付き含む）が `dind` のイメージストアに登録された時刻（pull・ビルド・タグ付けで登録される。同じ名前で取り込み直しても更新されない場合がある）、ビルドキャッシュが最後に使われた時刻（ボリュームは対象外） |
| `DIND_PRUNE_INTERVAL` | `24h` | `dind-prune` の定期実行間隔（起動直後に 1 回実行し、以後この間隔ごとに実行）。1 以上の整数と単位 1 つ（`s` / `m` / `h` / `d`）で指定する（例: `30m`、`24h`、`7d`）。`1h30m` のような組み合わせや `0` は不可で、不正な値の場合は何も削除せずエラー終了する |
| `ANTHROPIC_API_KEY` | （空） | 任意。Claude Code / OpenCode で Anthropic の API キー認証を使う場合に指定 |
| `OPENAI_API_KEY` | （空） | 任意。Codex CLI / OpenCode で OpenAI の API キー認証を使う場合に指定 |
| `GH_TOKEN` | （空） | 任意。GitHub CLI のトークンを環境変数で渡す場合に指定 |

### タイムゾーン

`app` コンテナのタイムゾーンは既定で UTC です。変更する場合は、リポジトリルートの `.env` または起動時の環境変数で `TZ`（例: `TZ=Asia/Tokyo`）を指定します（`TZ` を参照するコマンド・ランタイムに適用されます）。ホストのシェルで `TZ` を `export` している場合は、その値が `.env` の `TZ` より優先されます。なお、`dind` サイドカーは UTC のままです。

## カスタマイズ

`compose.yaml` や `Dockerfile` 本体を編集せずに、以下のファイルで設定やイメージを任意に上書き・カスタマイズできます。

- `compose.override.yaml`: ボリュームマウントやポート設定などを上書き・追加します（`docker compose` 実行時に自動で読み込まれます）。
- `Dockerfile.local`: ベースイメージに任意のパッケージやツールを追加します。

変更を反映するには、リポジトリルートでビルドして起動します。

```bash
docker compose build
docker compose up -d --wait
```

## クラウドストレージ

rclone で設定したクラウドストレージ（リモート `crypt` の `storage` ディレクトリ）を、`app` の `/mnt/storage` に普通のディレクトリとしてマウントして読み書きできます。既定では無効で、有効にした場合だけ `rclone` コンテナが起動し、`app` にマウントのための `SYS_ADMIN` 権限が付与され AppArmor の制限が外れます（`melon` ユーザーで動くプロセスはこの権限を持ちません）。

以下のコマンドはすべてリポジトリルートで実行します。

### 有効化する

`compose.override.yaml` で、`services.app` のクラウドストレージの例（`environment`・`cap_add`・`security_opt`・`depends_on`）と、`services.rclone` の例のコメントを外します。

```yaml
services:
  app:
    # （既存の image / build の設定はそのまま）
    environment:
      RCLONE_MOUNT: "1"
    cap_add:
      - SYS_ADMIN
    security_opt:
      - apparmor:unconfined
    depends_on:
      rclone:
        condition: service_started
        restart: true

  rclone:
    profiles: !reset []
```

### 初期設定する（起動前に 1 回）

一時コンテナで rclone のリモートを作成します。

```bash
docker compose run --rm rclone config
```

次の 2 つのリモートを順に作成します。

1. 保存先クラウドのリモート（名前は任意）
2. 1 で作成したリモートを対象とする `crypt` リモート（名前は `crypt` 固定）

設定は `rclone_config` ボリュームに保存されます。`crypt` のパスワード（設定した場合は第 2 パスワードも）は、設定ボリュームを失ったときの復号に必要なため別途控えておいてください。

### 起動して確認する

```bash
docker compose up -d --wait
docker compose exec -u melon app ls -la /mnt/storage
```

`docker compose logs app` に `entrypoint: mounted /mnt/storage` と出ていればマウント済みです。

### 動作

- Docker やホストの再起動後も自動でマウントし直します。
- `rclone` が動いていないときも `app` は起動し、使えるようになるまでマウントを再試行します。マウントされるまで `/mnt/storage` は読み取り専用の空ディレクトリで、`root` を含めどのユーザーも書き込めません。この間 `docker compose up --wait` は `rclone` が unhealthy のためエラーになるので、`docker compose logs rclone` を確認してください。
- `docker compose` で `rclone` を再起動したり設定変更で作り直したりすると、`app` も再起動されます（`rclone` が異常終了して自動で再起動した場合は、`app` は再起動されません）。
- ファイルの所有者は `PUID` / `PGID`（既定 `1001`）です。
- 書き込んだファイルは `rclone_cache` ボリュームに置かれたあと、非同期でクラウドへ送られます。未転送のまま停止した分は次回の起動後に送られますが、送信前に `rclone_cache` を削除すると失われます。
- NFS には認証がありません。ホストへはポートを公開していませんが、同じ Compose ネットワークのコンテナ（`app` から起動した内側コンテナを含む）からはネットワーク経由で到達できます。

### 無効化する

`compose.override.yaml` で有効化した行を再びコメントアウトしてから、`rclone` コンテナを停止・削除し、起動し直します（コメントアウトしただけでは `rclone` コンテナは動き続けます）。

```bash
docker compose rm -sf rclone
docker compose up -d --wait
```

`rclone_config` と `rclone_cache` は残ります。削除する場合は、未転送のファイルと `crypt` のパスワードを確認してから次を実行します（`melon` はプロジェクト名）。

```bash
docker volume rm melon_rclone_config melon_rclone_cache
```

## アドオン

`addons/` 以下に、機能ごとに分けたアドオンファイルを用意しています。必要なものだけをリポジトリルートの `compose.override.yaml` の `include:` で取り込んで使えます。アドオン固有の環境変数は各アドオンのディレクトリにある `env.example` にあり、詳しい使い方は各アドオンの README を参照してください。

| アドオン | 概要 |
|---|---|
| [Tailscale](addons/tailscale/README.md) | `dind` とネットワーク名前空間を共有して Tailscale を動かす |

## よく使う操作

```bash
# コンテナ内でシェルを開く（必ず -u melon を指定）
docker compose exec -u melon app bash

# Orca サーバーのログを確認する
docker compose logs -f app

# イメージを再ビルドして反映する
docker compose up --build -d --wait

# コンテナを停止・削除する（永続ボリュームのデータは残る）
docker compose down

# 永続ボリュームを含めて完全に初期化する（ワークスペースや認証情報もすべて削除されます）
docker compose down -v
```

### 複数環境の並列起動

`compose.yaml` の既定プロジェクト名は `melon` です。`-p` で別プロジェクト名を指定し、`ORCA_PORT` を分ければ複数セットを並列起動できます。

```bash
ORCA_PORT=6770 ORCA_PAIRING_ADDRESS=127.0.0.1 docker compose -p melon-sub up -d --wait
```

この例ではコンテナ名が `melon-sub-app-1` など、ボリューム名が `melon-sub_home` などになり、既定の `melon` プロジェクトとは別のボリュームを使います。`-p` を付けた環境を操作するときは、`docker compose -p melon-sub exec -u melon app bash` のように毎回同じ `-p` を指定してください。

## 運用上の注意点

- **`docker compose exec` には `-u melon` を付ける**
  - コンテナのエントリポイントは起動時の初期化のため `root` で起動してから `melon` へ権限を落とします。`docker compose exec` で `-u melon` を省略すると `root` ユーザーで実行されてしまうため、日常の操作では `-u melon` を指定してください。
- **Docker in Docker（`dind`）の制約**
  - `app` 内の `docker` / `docker compose` はサイドカーの `dind` へ自動接続されます。ネットワーク名前空間を共有しているため、内側コンテナが `127.0.0.1` に公開したポートへ `app` 内から `127.0.0.1:<port>`（`localhost:<port>`）で直接アクセスできます。
  - `docker run -v` や `docker compose` のバインドマウントで `app` と内側コンテナが共有できるパスは **`/home/melon/orca/workspaces`**（Orca の既定ワークスペース）と **`/tmp`** の 2 か所のみです。それ以外のパスを指定しても `dind` 側からは参照できません。
  - `/tmp` はメモリ上の `tmpfs`（上限は既定でホストメモリの半分）として共有されるため、大容量ファイルの配置には注意してください。
  - 内側コンテナが `root` 権限でワークスペースや `/tmp` に作成したファイルは、`melon` ユーザーから削除できない場合があります。必要に応じて `--user "$(id -u):$(id -g)"` を指定して実行してください。
  - `dind` は特権コンテナで動作し、`app` 内のプロセス（AI エージェント等）は `dind` デーモンを操作できます。ホスト OS との隔離境界は Docker 実行環境（VM 等）に依存する前提で運用してください。
- **`PUID` / `PGID` を変更するときは一度 `docker compose down` する**
  - 既存の永続ボリューム（`/home/melon`・`/nix`）の所有権は起動時に自動で付け替えられます（配下にバインドマウントしたホストのディレクトリは対象外）。ただし共有 `/tmp` に旧 UID 所有の一時ファイルが残るのを防ぐため、`PUID` / `PGID` を変更する場合は `docker compose down` してから起動し直してください。
- **同一ボリュームの重複起動は不可**
  - 1 つの `home` ボリュームを同時に使用できる `app` コンテナは 1 つだけです。同じボリュームに対して 2 つ目を起動しようとするとエラーで終了します。
