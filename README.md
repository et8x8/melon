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

`compose.yaml` で変更できる環境変数は以下のとおりです。リポジトリルートの `env.example` を `.env` にコピーして、変更したい項目を設定して使うこともできます。起動時にシェルで指定した環境変数（例: クイックスタートの `ORCA_PAIRING_ADDRESS=127.0.0.1 docker compose up ...`）は、`.env` の値より優先されます。

| 環境変数 | 既定値 | 説明 |
|---|---|---|
| `ORCA_PAIRING_ADDRESS` | `127.0.0.1` | ペアリング URL に埋め込む接続先アドレス |
| `ORCA_BIND_ADDRESS` | `127.0.0.1` | ホスト側で Orca サーバーのポートを公開するバインドアドレス（コンテナ内の待受アドレスを決める `ORCA_BIND` とは別物）。別端末から接続する場合は特定の IP または `0.0.0.0` を指定 |
| `ORCA_PORT` | `6769` | ホストへ公開する Orca サーバーのポート番号 |
| `PUID` / `PGID` | 未指定時は `1001` / `1001` | コンテナ内ユーザー `melon` の UID / GID（`0` は指定不可）。ホストのディレクトリを追加マウントする際などに指定（例: `PUID=$(id -u) PGID=$(id -g)`） |
| `TZ` | `UTC` | `app` コンテナのタイムゾーン（例: `Asia/Tokyo`）。詳細は下の「[タイムゾーン](#タイムゾーン)」を参照 |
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

## アドオン

`addons/` 以下に、機能ごとに分けたアドオンファイルを用意しています。必要なものだけを `compose.override.yaml` の `include:` で取り込んで使えます。アドオンごとの環境変数は、各アドオンのディレクトリにある `env.example` にまとめています。

| ファイル | サービス | 役割 |
|---|---|---|
| `addons/tailscale/tailscale.yaml` | `tailscale` | `dind` とネットワーク名前空間を共有して Tailscale を動かす（環境変数 `TS_AUTHKEY`、状態は `tailscale_state` ボリュームに永続化） |

### 1. `compose.override.yaml` で有効化する

`compose.override.yaml` で、`include:` の見出し行と使いたいアドオンの行のコメントを外します。

```yaml
include:
  - addons/tailscale/tailscale.yaml
```

Tailscale 経由だけで接続し、ホスト側へ Orca のポートを公開しない場合は、`compose.override.yaml` の `services:` 配下にある以下のコメントも外します。

```yaml
  dind:
    ports: !reset []
```

### 2. Tailscale を認証して起動する

初回起動時の認証方法は次の 2 通りです。一度認証すると状態が `tailscale_state` ボリュームに保存されるため、次回以降の起動では再認証不要です。

#### 方法 A: 認証キー（`TS_AUTHKEY`）を使う

テンプレートをコピーして `addons/tailscale/.env` を作成し、`TS_AUTHKEY` の行のコメントを外して認証キーを設定します（リポジトリルートの `.env` でも指定でき、両方にある場合はルートの `.env` が優先されます）。

```bash
cp addons/tailscale/env.example addons/tailscale/.env
```

```dotenv
TS_AUTHKEY=<認証キー>
```

設定後、リポジトリルートで起動します。

```bash
docker compose up -d --wait
```

#### 方法 B: 認証キーを使わずブラウザで認証する

`TS_AUTHKEY` を設定せずにリポジトリルートで起動します。

```bash
docker compose up -d --wait
```

起動から約 60 秒以内に、ログに表示される URL（`https://login.tailscale.com/a/...`）をブラウザで開いて Tailscale アカウントでのログインまで完了させます。

```bash
docker compose logs -f tailscale
```

時間切れでコンテナが終了した場合は、もう一度 `docker compose up -d --wait` を実行すると新しい URL が発行されます。

### 3. Tailscale 経由で接続する（`ORCA_PAIRING_ADDRESS` の設定）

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

### 4. 無効化する

アドオンを無効化する場合は、`compose.override.yaml` で該当行をコメントアウトしたうえで `--remove-orphans` を付けて実行し、既存のアドオンコンテナも停止・削除します（ホスト側へのポート公開を戻す場合は、`dind:` と `ports: !reset []` の行もコメントアウトし直してください）。

```bash
docker compose up -d --wait --remove-orphans
```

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
