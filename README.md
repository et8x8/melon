# melon

Orca リモートサーバー（`orca-ide serve`）と AI エージェント CLI・開発ツール・Docker in Docker（DinD）をまとめた Docker Compose 環境です。

ローカルの Orca クライアント（デスクトップ／モバイル）からペアリング接続し、ホスト環境から隔離されたコンテナ内で開発作業や `docker` 操作を行えます。

## 同梱ツール

`app` コンテナ（Ubuntu 24.04 ベース、`amd64` / `arm64` 対応、既定タイムゾーンは JST / `Asia/Tokyo`）には以下のツールが入っています。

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

`docker compose` は同じディレクトリにある `compose.override.yaml` を自動で読み込みます。既定では `app` は `Dockerfile.local` から `melon-local:latest` としてビルドされ、本リポジトリの `Dockerfile` でビルドされるベースイメージ（`ghcr.io/et8x8/melon:latest`）は `app-init` が利用します。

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

| 接続元の範囲 | `ORCA_PAIRING_ADDRESS` の指定例 |
|---|---|
| 同じマシン内からのみ接続 | `127.0.0.1`（既定値） |
| 同じ LAN 内の別端末からも接続 | ホストの LAN IP、または macOS なら `$(scutil --get LocalHostName).local` |
| 別ネットワーク（外出先など）からも接続 | Tailscale の IP または MagicDNS（`<ホスト名>.<tailnet>.ts.net`） |

- 既定の待受ポートはローカルの Orca デスクトップ（`6768`）と競合しないよう **`6769`** です（`ORCA_PORT` で変更可能）。
- 初期化サービス（`app-init`）と `dind` サイドカーの起動完了まで待機するため、`app` 単体ではなく全サービスを対象に起動してください。
- 既定では `compose.override.yaml` が自動で読み込まれ、`app` は `Dockerfile.local` からローカルビルド（`melon-local:latest`）されるため、初回起動時や更新時は `--build`（または事前の `docker compose build`）が必要です。`compose.override.yaml` を使わずに `compose.yaml` の標準構成だけで起動したい場合は、`docker compose -f compose.yaml up -d --wait` のように `-f compose.yaml` を明示してください。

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
| `ORCA_PORT` | `6769` | ホストへ公開する Orca サーバーのポート番号 |
| `PUID` / `PGID` | 未指定時は `1001` / `1001` | コンテナ内ユーザー `melon` の UID / GID（`0` は指定不可）。ホストのディレクトリを追加マウントする際などに指定（例: `PUID=$(id -u) PGID=$(id -g)`） |
| `DIND_VERSION` | `29.10.1` | `dind` サイドカーに使う公式 `docker:<version>-dind` イメージのバージョン |
| `ANTHROPIC_API_KEY` | （空） | 任意。Claude Code / OpenCode で Anthropic の API キー認証を使う場合に指定 |
| `OPENAI_API_KEY` | （空） | 任意。Codex CLI / OpenCode で OpenAI の API キー認証を使う場合に指定 |
| `GH_TOKEN` | （空） | 任意。GitHub CLI のトークンを環境変数で渡す場合に指定 |

### タイムゾーン

`app` コンテナのタイムゾーンは既定で JST（`Asia/Tokyo`）です。別のタイムゾーンを使いたい場合は、`compose.yaml`（または `compose.override.yaml`）の `app` サービスの `environment` で環境変数 `TZ`（例: `TZ: UTC`）を指定して上書きできます（`TZ` を参照するコマンド・ランタイムに適用されます）。なお、`dind` サイドカーは UTC のままです。

## カスタマイズ

`compose.yaml` や `Dockerfile` 本体を編集せずに、ユーザーごとの環境変数・ボリュームマウント・追加ツールを設定できるよう、`compose.override.yaml` と `Dockerfile.local` を用意しています。

`docker compose` は `compose.override.yaml` を自動で読み込み、`app` サービスを `Dockerfile.local` から `melon-local:latest` としてビルドします（`Dockerfile.local` は `additional_contexts` 経由で `app-init` のベースイメージ `ghcr.io/et8x8/melon:latest` を参照します）。そのため、既定では `app` のローカルビルドが必要です。

### 環境変数・マウント・追加ツールの反映手順

1. 必要に応じて以下のファイルを編集します（ファイル内にコメントアウトされた記述例があります）。
   - `compose.override.yaml`: `services.app` の `environment` や `volumes` を追記・上書きする
   - `Dockerfile.local`: `apt` パッケージや独自バイナリなどの追加インストール手順を書く
2. `compose.override.yaml` を編集した場合は、構文に誤りがないか確認します。

   ```bash
   docker compose config --quiet
   ```

   問題がなければ何も出力されません。`docker compose config`（`--quiet` なし）は展開済みの環境変数（API キーやトークンなど）もそのまま出力するため、ログや画面共有へ貼り付けないよう注意してください。

3. イメージをビルドしてコンテナへ反映します（`compose.override.yaml` の `environment` / `volumes` のみ変更した場合は `docker compose up -d` だけで反映されます）。

   ```bash
   docker compose build
   docker compose up -d
   ```

### `compose.override.yaml` を使わずに起動する

`compose.override.yaml` を読み込まずに `compose.yaml` の標準構成だけで起動・操作したい場合は、`-f compose.yaml` を明示します。

```bash
ORCA_PAIRING_ADDRESS=127.0.0.1 docker compose -f compose.yaml up -d --wait
```

### `Dockerfile.local` の注意点

- **ツールは `/home/melon` と `/nix` の外に配置する**
  - `/home/melon` と `/nix` は実行時に永続ボリュームがマウントされるため（初回起動時も `app-init` がベースイメージの内容で初期化するため）、`Dockerfile.local` でこれらの配下に配置したファイルは実行時に見えません。追加ツールは `/usr/local/bin` や `/opt` などに配置してください。
- **`USER root` と `ENTRYPOINT` を維持する**
  - ベースイメージは `USER root` で終了し、エントリポイントで初期化後に `melon` へ権限を落とす構成です。途中で `USER` を切り替えた場合は最後に `USER root` へ戻し、`ENTRYPOINT` や `CMD` は上書きしないでください。
- **`PATH` を上書きするときは既存の値を残す**
  - `ENV PATH` を変更する場合は `ENV PATH="/opt/foo/bin:${PATH}"` のようにベースイメージの `PATH` を引き継いでください。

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
