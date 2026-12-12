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

| ボリューム | 実際のボリューム名 | 内容 |
|---|---|---|
| `home` | `melon_home` | `app` の `/home/melon`（Orca の状態・ペアリング情報・各 CLI の認証情報・ワークスペース） |
| `nix` | `melon_nix` | `app` の `/nix`（`devbox` が取得する Nix ストア） |
| `dind_certs_ca` | `melon_dind_certs_ca` | `dind` が生成する TLS の CA |
| `dind_certs_client` | `melon_dind_certs_client` | `dind` が生成する TLS のクライアント証明書 |
| `dind_data` | `melon_dind_data` | `dind` のイメージ・ビルドキャッシュ・コンテナ |
| `docker_shared_tmp` | `melon_docker_shared_tmp` | `app` と `dind` が共有する `/tmp`（メモリ上の `tmpfs`） |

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

`compose.yaml` で変更できる環境変数は以下のとおりです。

| 環境変数 | 既定値 | 説明 |
|---|---|---|
| `ORCA_PAIRING_ADDRESS` | `127.0.0.1` | ペアリング URL に埋め込む接続先アドレス |
| `ORCA_BIND_ADDRESS` | `127.0.0.1` | ホスト側で Orca サーバーのポートを公開するバインドアドレス（コンテナ内の待受アドレスを決める `ORCA_BIND` とは別物）。別端末から接続する場合は特定の IP または `0.0.0.0` を指定 |
| `ORCA_PORT` | `6769` | ホストへ公開する Orca サーバーのポート番号 |
| `PUID` / `PGID` | 未指定時は `1001` / `1001` | コンテナ内ユーザー `melon` の UID / GID（`0` は指定不可）。ホストのディレクトリを追加マウントする際などに指定（例: `PUID=$(id -u) PGID=$(id -g)`） |
| `DIND_VERSION` | `29.10.2` | `dind` サイドカーに使う公式 `docker:<version>-dind` イメージのバージョン |
| `ANTHROPIC_API_KEY` | （空） | 任意。Claude Code / OpenCode で Anthropic の API キー認証を使う場合に指定 |
| `OPENAI_API_KEY` | （空） | 任意。Codex CLI / OpenCode で OpenAI の API キー認証を使う場合に指定 |
| `GH_TOKEN` | （空） | 任意。GitHub CLI のトークンを環境変数で渡す場合に指定 |

### タイムゾーン

`app` コンテナのタイムゾーンは既定で UTC です。別のタイムゾーンを使いたい場合は、`compose.override.yaml` の `app` サービスの `environment` で環境変数 `TZ`（例: `TZ: Asia/Tokyo`）を指定して上書きできます（`TZ` を参照するコマンド・ランタイムに適用されます）。なお、`dind` サイドカーも UTC です。

## カスタマイズ

`compose.yaml` や `Dockerfile` 本体を編集せずに、以下のファイルで設定やイメージを任意に上書き・カスタマイズできます。

- `compose.override.yaml`: 環境変数やボリュームマウントなどの設定を上書き・追加します（`docker compose` 実行時に自動で読み込まれます）。
- `Dockerfile.local`: ベースイメージに任意のパッケージやツールを追加します。

変更を反映するには、リポジトリルートでビルドして起動します。

```bash
docker compose build
docker compose up -d --wait
```

## アドオン

`addons/` 以下に、機能ごとに分けたアドオンファイルを用意しています。必要なものだけを `compose.override.yaml` の `include:` で取り込んで使えます。他のアドオンに依存するファイルは自動では取り込まれないため、依存先も併せて `include:` に並べてください（不足していると `docker compose config` がエラーで止まります）。

| ファイル | サービス | 役割 |
|---|---|---|
| `addons/tailscale/tailscale.yaml` | `tailscale` | `dind` とネットワーク名前空間を共有して Tailscale を動かす（環境変数 `TS_AUTHKEY`、状態は `tailscale_state` ボリュームに永続化） |
| `addons/gitea/gitea.yaml` | `gitea` | `dind` とネットワーク名前空間を共有して Gitea（SSH 無効、`gitea_data` / `gitea_config` に永続化）を動かす（rclone 不要で単体動作） |
| `addons/rclone/rclone.yaml` | `rclone-mount` | `app` と `gitea` で共用する rclone マウント。`crypt:storage` 全体を `addons/rclone/storage`（UID/GID は `PUID` / `PGID`、既定 `1001`、umask `007`）へマウントする（環境変数 `RCLONE_VFS_CACHE_MODE` 既定 `full`、キャッシュは `rclone_cache` ボリュームに保存） |
| `addons/gitea/storage.yaml` | `gitea`（設定追加） | `gitea` 本体に `addons/rclone/storage/gitea` を `/mnt/storage/gitea` としてマウントする（LFS の保存先などに利用可）。`gitea` と `rclone` に依存 |
| `addons/gitea/backup.yaml` | `gitea-dump` | Gitea ダンプ（zip）を自動取得してマウント先（既定 `/mnt/storage/gitea/backup` ＝ `crypt:storage/gitea/backup/`、`GITEA_BACKUP_DIR` で変更可）へ保存・世代削除する。`gitea` と `rclone` に依存 |

### 1. `compose.override.yaml` で有効化する

`compose.override.yaml` で、`include:` の見出し行と使いたいアドオンの行のコメントを外します。`addons/gitea/storage.yaml` と `addons/gitea/backup.yaml` を使う場合は、`addons/gitea/gitea.yaml` と `addons/rclone/rclone.yaml` の両方も有効にしてください。

```yaml
include:
  - addons/tailscale/tailscale.yaml
  - addons/gitea/gitea.yaml
  - addons/rclone/rclone.yaml
  - addons/gitea/storage.yaml  # gitea と rclone の両方が必要
  - addons/gitea/backup.yaml   # gitea と rclone の両方が必要
```

`rclone` アドオンのストレージを `app` から使う場合は、同じ `compose.override.yaml` の `services.app` 配下で、`volumes:` のマウント行と `depends_on:` のコメントも外します。`./addons/rclone/storage/app` のみを `/mnt/storage/app` としてマウントするため、`app` から `gitea/` 配下は見えません。また `depends_on` により `rclone-mount` の起動完了（healthy）を待ち、`rclone-mount` 再起動時は `app` も連動して再起動します。

```yaml
services:
  app:
    volumes:
      - ./addons/rclone/storage/app:/mnt/storage/app
    depends_on:
      rclone-mount:
        condition: service_healthy
        restart: true
```

`gitea` アドオンを `tailscale` アドオンなしで単独有効化する場合、`compose.yaml` の `dind` は Orca 用ポートのみを公開しているため、Gitea（`3000/TCP`）へ接続するには `tailscale` アドオンを併用するか、`compose.override.yaml` で `dind` にホスト側の待受ポートを追加します（例: ローカルのみへ公開する場合）。

```yaml
services:
  dind:
    ports:
      - "127.0.0.1:3000:3000"
```

### 2. rclone の初期設定（cloud リモート・crypt リモート）

`rclone` アドオンは、rclone 設定ボリューム（`rclone_config`）に `crypt` という名前の crypt リモートが設定されている前提で動きます。初回は起動する前に `addons/rclone/rclone.yaml` を `include:` で有効化したうえで、次のコマンドで対話設定します。

```bash
docker compose run --rm --entrypoint rclone rclone-mount config
```

対話プロンプトで次の順に作成します。

1. 実体のクラウドストレージを指す **cloud リモート**（名前は任意）を作成する
2. その cloud リモートを対象とする **crypt リモート**を、名前 **`crypt`** で作成する

設定（crypt リモートのパスワードを含む）は rclone 設定ボリューム（`rclone_config`）の中にのみ保存されます。`docker compose down -v` などでボリュームを削除する前に、パスワードを別途控えておいてください。

`rclone-mount` の VFS キャッシュモードは環境変数 `RCLONE_VFS_CACHE_MODE`（既定 `full`）で変更でき、キャッシュは `rclone_cache` ボリュームに保存されます。既定の `full` ではクラウドへの転送は書き込み完了後に非同期で行われるため、書き込み直後にコンテナを停止すると未転送のデータが残る場合があります。

### 3. 起動・反映と無効化

設定後、リポジトリルートで起動・反映します。

```bash
docker compose up -d --wait
```

アドオンを無効化する場合は、`compose.override.yaml` で該当行をコメントアウトしたうえで `--remove-orphans` を付けて実行し、既存のアドオンコンテナも停止・削除します。

```bash
docker compose up -d --wait --remove-orphans
```

### 4. Gitea の自動バックアップとリストア

`addons/gitea/backup.yaml` を `addons/gitea/gitea.yaml`・`addons/rclone/rclone.yaml` と併せて有効にして起動すると、`gitea-dump` が自動でバックアップを行います。

- `gitea` の起動完了と `rclone-mount` のマウント完了（healthcheck が healthy）を待ってから起動し（`rclone-mount` 再起動時は連動して再起動）、直後と以後 `GITEA_BACKUP_INTERVAL`（既定 `24h`）ごとに、Gitea ダンプ（`gitea-dump-<UTC>.zip`）を `GITEA_BACKUP_DIR`（既定 `/mnt/storage/gitea/backup` ＝ `crypt:storage/gitea/backup/`）へ保存します。
- 実行前に `/proc/mounts` で `/mnt/storage/gitea` が `fuse.rclone` としてマウントされているかを確認し、未マウントの回は失敗として扱います。保存に成功すると、`GITEA_BACKUP_RETENTION_DAYS`（既定 `30`）日より古いダンプを削除します。なお、`rclone-mount` の既定の VFS キャッシュモード `full` では、ファイル書き込み完了後にクラウドへの転送が非同期で行われます。
- `.env` や起動時の環境変数で以下を変更できます。
  - `GITEA_BACKUP_DIR`: バックアップ先のコンテナ内パス（既定 `/mnt/storage/gitea/backup`。クラウドへ保存されるよう `/mnt/storage/gitea` 配下を指定）
  - `GITEA_BACKUP_INTERVAL`: `sleep` に渡すバックアップ間隔（例: `24h`、既定 `24h`）
  - `GITEA_BACKUP_RETENTION_DAYS`: バックアップの保持日数（既定 `30`）

すぐにバックアップを取りたい場合は、`gitea-dump` を再起動します。

```bash
docker compose restart gitea-dump
```

なお、`GITEA_BACKUP_DIR` などの環境変数を変更した場合は `docker compose restart` では反映されないため、`docker compose up -d gitea-dump` でコンテナを作り直してください。

#### Gitea ダンプからのリストア概要

1. `gitea` コンテナを停止し、バックアップ先（既定 `crypt:storage/gitea/backup/`）から対象の Gitea ダンプ（zip）を取得して展開する
2. 展開した `app.ini` を `gitea_config` ボリューム（`/etc/gitea/app.ini`）へ、`data/` の中身を `gitea_data` ボリュームの `/var/lib/gitea` へ、`repos/` の中身を `/var/lib/gitea/git/repositories` へ配置する（所有者は UID/GID `1000`。`data/` に同梱される `data/gitea.db` は除外するか削除しておく）
3. `sqlite3` を使う別コンテナ（例: `alpine`）で `gitea_data` ボリュームをマウントし、空の `/var/lib/gitea/data/gitea.db` へ `gitea-db.sql` をインポートして所有者を UID/GID `1000` に合わせたあと、`gitea` コンテナを起動する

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
