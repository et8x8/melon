# Docker リモート実行構成（Orca + `yesand` + AI エージェント + DinD）

Orca リモートサーバー（`orca serve`）と `yesand`、および複数の AI エージェント CLI（`claude` / `codex` / `agy` / `hermes`）・`rtk`・`nono`・`devbox`（Nix 込み）・`chezmoi`・`gh`・Docker CLI（Buildx / Compose プラグイン）・Go ツールチェーンを収めた **`orca-yesand` コンテナ** と、Docker in Docker 用の公式 **`docker:dind` サイドカーコンテナ**（および起動時にボリュームのサブパスと所有権を整えて終了するワンショット初期化サービス **`orca-home-init`**）の Compose 構成（`docker/compose.yaml`）です。

ローカルの Orca デスクトップ／モバイルクライアントからこの環境へペアリング接続するだけで、ホスト OS を汚さずに `yesand` による複数エージェント協調開発およびコンテナ内からの `docker` 操作を実行できます。

---

## ベースイメージとビルド構成

本 Dockerfile は開発用途向けであり、イメージサイズ削減よりも、関連ファイルやランタイムの欠落による AI エージェントの機能不全・障害調査コストを防ぐことを優先しています。そのため、マルチステージビルドは **`yesand` 本体のビルド（`yesand-builder` ステージ）だけ** に限定し、それ以外のすべてのツールは最終イメージ（`runtime` ステージ）へ直接インストールします。

また、サプライチェーン攻撃のリスクを避けるため、Hermes Agent を含むすべてのツールは **各公式手順または公式が提供するイメージのビルド方法と同一の手順** のみを使用し、サードパーティ製の手順は使用しません。

再ビルド時のキャッシュ効率を高めるため、`Dockerfile` では重く変更頻度の低い処理（OS パッケージ・Nix・基盤ツール等）を前方に、更新頻度の高い処理（AI エージェント群・`yesand` バイナリや `entrypoint.sh` のコピー等）を後方に配置しています。

| ステージ | ベースイメージ | 役割 |
|---|---|---|
| `yesand-builder` | **`golang:1.27.4`** | `yesand` を静的リンク＋シンボル除去（`CGO_ENABLED=0 -trimpath -ldflags="-s -w"`）でビルドし、`/usr/local/bin/yesand` だけを最終イメージへコピー |
| `runtime`（最終） | **`ubuntu:24.04`** | 実行時パッケージ＋`yesand`＋以下の各ツールを公式手順で導入し、非 root ユーザー `agent` で実行 |

`runtime` ステージでの導入方法は次のとおりです。

| ツール | 導入方法（公式手順） |
|---|---|
| Orca | リリースの `.deb`（`orca-ide_<version>_<arch>.deb`）を `apt-get install` で導入（[Install → Linux](https://github.com/stablyai/orca/blob/main/docs/site/content/docs/install.mdx)）。`/opt/Orca` に配置され、`/usr/bin/orca-ide serve` で起動します |
| Go | `go<version>.linux-<arch>.tar.gz` を `/usr/local` へ展開（[go.dev/doc/install](https://go.dev/doc/install)） |
| `nono` | `curl -fsSL https://nono.sh/install.sh \| sh`（`NONO_INSTALL_DIR=/usr/local/bin`、展開後に `root:root`・`0755` へ正規化） |
| `gh` | GitHub CLI 公式 apt リポジトリ（[install_linux.md](https://github.com/cli/cli/blob/trunk/docs/install_linux.md)） |
| `docker` | Docker 公式 apt リポジトリ（[docs.docker.com/engine/install/ubuntu](https://docs.docker.com/engine/install/ubuntu/)）から `docker-ce-cli`・`docker-buildx-plugin`・`docker-compose-plugin` を導入（デーモンは `dind` サイドカー） |
| `chezmoi` | `sh -c "$(curl -fsLS get.chezmoi.io)" -- -b /usr/local/bin` |
| `devbox` | `curl -fsSL https://get.jetify.com/devbox \| bash -s -- -f`（`-f` は確認プロンプトの省略。ランチャーを `chmod 0755` して非 root 実行可能化） |
| `codex` | 公式インストーラ（`https://chatgpt.com/codex/install.sh`、`CODEX_INSTALL_DIR=/usr/local/bin`、展開後に `root:root`・`a+rX,go-w` へ正規化） |
| `claude` | 公式 devcontainer と同じ `npm install -g --allow-scripts=@anthropic-ai/claude-code @anthropic-ai/claude-code@<version>`（`NPM_CONFIG_PREFIX=/opt/agents/npm-global`。npm 12 でネイティブバイナリ配置の `postinstall` を許可） |
| `agy` | 公式インストーラ（`https://antigravity.google/cli/install.sh`、`--dir /opt/agents/bin`） |
| `rtk` | 公式インストーラ（`https://raw.githubusercontent.com/rtk-ai/rtk/refs/heads/master/install.sh`、`RTK_INSTALL_DIR=/usr/local/bin`、`root:root`・`0755`、バイナリ導入のみ） |
| `hermes` | 公式 Dockerfile（v0.23.5・Immutable install tree 構成）の各ステージ手順を `runtime` ステージ内で順に実行し、`/opt/hermes` へ導入（s6-overlay・Bot Screen・Debian 固有 `docker-cli` は除外） |
| Nix | `curl --proto '=https' --tlsv1.2 -L https://nixos.org/nix/install \| sh -s -- --no-daemon` によるシングルユーザー導入（ユーザー `agent` で実行） |

### `ubuntu:24.04` をランタイムベースに選んだ理由

1. **Orca 公式ヘッドレス Linux 構成との互換性**: Orca のヘッドレス Linux サーバー／Docker 構成は `ubuntu:24.04`（Electron/Chromium 用の `t64` 系共有ライブラリを含む）で動作実績があります。
2. **軽量性と新 glibc の両立**: `ubuntu:24.04` のベースサイズは約 78MB（`debian:bookworm-slim` の約 75MB とほぼ同等）でありながら、glibc 2.39 を備えるため `agy`・`nono`・Electron 等の最新ネイティブバイナリと互換性が高いです。
3. **Hermes 同梱ツールチェーンの共有**: Hermes の公式手順により、`pm` が固定した版の Python（3.14）・`node`・`npm`・`npx`・`ffmpeg`・`ffprobe`・`rg` が `/usr/local/bin` へリンクされます（PATH 上の `python3` は Hermes の Python 3.14 になります）。Claude Code はこの `npm` を用いてイメージ層へ導入しています。

### セキュリティ設計と永続化のポイント

* **コンテナ境界によるホスト保護**: `orca-yesand` 内で `orca orchestration`（ローカル Unix ソケット）を連携させつつ、ホスト OS のファイル・認証情報からはコンテナ境界で隔離します。
* **実行バイナリの改ざん防止と UID/GID マッピング（`PUID` / `PGID`）**: `yesand`・`nono`・`rtk`・各 CLI・`/opt/Orca`・`/opt/agents`・`/opt/hermes`・`/usr/libexec/docker` はすべて `root:root` 所有・グループ／その他書き込み不可（`go-w`）でコンテナイメージ層に配置し、ビルドの最終層で条件違反があれば失敗するよう自動検査しています。イメージの `ENV PATH` もシステムおよびイメージ層を先頭、利用者書き込み可能領域（Nix・`/home/agent/.local/bin`）を末尾に配置しています。ホスト側のディレクトリをコンテナへマウントした際の UID/GID 不一致を防ぐため、起動時の環境変数 `PUID` / `PGID`（既定: 現在の `agent` ユーザーと同じ `1001` / `1001`、`0` や使用中のシステムアカウント 1000 未満は拒否。一般アカウント 1000 以上と衝突する場合は `ubuntu` 等を削除して割り当て）に応じて、`entrypoint.sh`（bash＋Ubuntu 標準コマンドのみ。Python や Go バイナリには依存しない）が `agent` ユーザーの UID/GID とボリューム内（`/home/agent`・`/nix`・`/var/lib/hermes-install-state`）の所有権を付け替えたうえで（`find -P -xdev`・`chown -h` でシンボリックリンク非追従・マウント境界越え防止、`PUID`/`PGID` を後から変更して作り直した際も既存ボリュームを自動付け替え）、`setpriv` で非 root ユーザー `agent` へ権限降格してから Orca サーバーを起動します（コンテナは長時間稼働が基本であり、追加ランタイム依存を避ける方針を優先して、`restart: unless-stopped` による自動再起動時を含めシェルコマンドによる所有権付け替えに残る理論上の TOCTOU は既知制約として許容します）。`security_opt: no-new-privileges:true` を維持しているため、`setuid` やファイルケーパビリティによる権限昇格（共有ワークスペース経由の昇格を含む）も無効化されます（`sudo` は未導入、`ping` は ICMP datagram socket により動作します）。
* **`machine-id` の永続化とボリューム排他**: `/etc/machine-id`（および `/var/lib/dbus/machine-id`）は永続ボリューム上の `/home/agent/.config/yesand/machine-id` へのシンボリックリンクとし、初回起動時に一度だけ生成します。Orca（`orcad`）のインスタンスロックと資格情報ストアがこの ID に紐づくため、イメージを再ビルドしても ID が変わらず起動失敗や資格情報の分断を防げます。また、起動時に `/home/agent/.config/yesand/volume.lock` で `flock` による排他ロックを保持するため、1 つの `orca-home` ボリュームを同時に使える `orca-yesand` コンテナは 1 つだけです（2 つ目の `orca-yesand` はエラー終了します。なお `dind` サイドカーは `orca-home` のうち `orca/workspaces` サブパスのみを共有します）。
* **Docker in Docker（`dind` サイドカー）の設計とセキュリティ前提**:
  * 公式 `docker:${DIND_VERSION:-29.10.1}-dind` を `privileged: true` のサイドカーとして起動し、`orca-yesand` は `network_mode: "service:dind"` で `dind` と同一のネットワーク名前空間を共有します（Orca ポート `${ORCA_PORT:-6769}` の公開は `dind` 側へ配置し、Docker デーモンのポート `2376` はホストへ公開しません）。`orca-yesand` からは TLS（`DOCKER_HOST=tcp://localhost:2376`、`DOCKER_TLS_VERIFY=1`、`DOCKER_CERT_PATH=/certs/client`）で接続し、クライアント証明書は `dind-certs-client` ボリューム経由で読み取り専用（`:ro`）マウントします。CA 鍵は `dind-certs-ca`・イメージやビルドキャッシュは `dind-data` に永続化します。
  * 同一ネットワーク名前空間を共有しているため、内側コンテナが `-p 127.0.0.1::<port>` 等で公開したポートに、`orca-yesand` から `127.0.0.1:<port>`（および `localhost:<port>`）でそのまま到達できます（証明書の SAN が `localhost` / `127.0.0.1` / `::1` のみのローカルサービスも検証が通ります）。
  * `docker run -v` や `docker compose` の bind mount を解決できるよう、次の 2 つのパスを `orca-yesand` と `dind` の両方に同じパスでマウントしています：
    * **ワークスペース**: `orca-home` の `orca/workspaces` サブパス（Orca の既定ワークスペース）を `/home/agent/orca/workspaces` に共有
    * **一時ディレクトリ (`/tmp`)**: `tmpfs` の共有ボリューム `docker-shared-tmp`（`mode=1777`、`nocopy: true`）を両方の `/tmp` に共有（`mktemp -d` で作成した一時ディレクトリをそのまま `-v` で渡せます。`entrypoint.sh` は `Xvfb` 起動前に古い `/tmp/.X99-lock`・`/tmp/.X11-unix/X99` を削除します。なお、`PUID` を変更して作り直す際に旧 UID 所有の Xvfb ロックが共有 `/tmp` に残っていると削除できないため、`PUID` 変更時は一度 `docker compose down` してから起動してください）
  * **既知の制約・セキュリティ前提**:
    * `/certs/client` のクライアント鍵を読める `orca-yesand` 内のプロセス（エージェント、および Orca ソケット経由の既知制約によりサンドボックス内ワーカーも間接的に）は特権 `dind` デーモン全体の管理権限を持ち、共有ディレクトリ（`orca/workspaces`・`/tmp`）の改変や Docker ホスト（VM 等）への脱出リスクが内在します（公式 `docker:dind` サイドカー構成における既知の前提として許容）。
    * `/tmp` はディスクではなくメモリ上の `tmpfs` となります（上限は既定でホストメモリの半分）。
    * 内側コンテナが `root` で作成したファイル・ディレクトリは共有ワークスペースや `/tmp` 上で `root` 所有となり、`root` が作ったディレクトリ内のファイルは `agent` から削除できません。必要に応じて `--user "$(id -u):$(id -g)"`（`PUID`/`PGID` と同じ値）を指定して実行してください。
* **Hermes Agent のランタイムとユーザー設定の分離**: Hermes Agent のランタイム（sealed venv・ツール・フロントエンド一式）は永続ボリューム（`docker/compose.yaml` の `volumes`）へ入れずコンテナイメージ層の `/opt/hermes` に配置するため、イメージ再ビルド時に確実に最新ランタイムへ更新されます。一方、ユーザー設定・認証情報・セッション・メモリ等のユーザーデータ（`HERMES_HOME=/home/agent/.hermes`）は永続ボリューム（`orca-home`）へ保存され、コンテナを破棄・再作成しても保持されます。
  * なお、Hermes のツール（`node`・`chromium` 等のバイナリ）はイメージ内の `/opt/hermes/tools` を優先して使います。イメージに無い版のツールに限り、永続ボリューム上の `HERMES_HOME/tools` にあるものも使われます（利用者が `hermes pm install <tool>` で明示的に追加したものを含みます。遅延インストールは `HERMES_DISABLE_LAZY_INSTALLS=1` で無効化しているため自動では追加されません）。
* **Nix の `sandbox = false` 設定について**: Docker の既定設定では Nix のビルドサンドボックスに必要な Linux user namespace を作成できないため、Nix 公式 wiki（Nix Installation Guide）が最後の手段として案内している `sandbox = false` を `/etc/nix/nix.conf` に設定しています。

---

## 起動手順

### Compose プロジェクト名とリソース名

`docker/compose.yaml` はトップレベルに **`name: yesand`** を設定しており、`container_name` は固定していません。他プロジェクトのリソースと衝突しないよう、既定で次の名前が使われます：

* **コンテナ**: `yesand-orca-yesand-1`・`yesand-dind-1`（起動時のみ一時実行されるワンショット初期化サービス `yesand-orca-home-init-1` を含む）
* **ボリューム**: `yesand_orca-home`・`yesand_orca-nix`・`yesand_dind-data`・`yesand_dind-certs-ca`・`yesand_dind-certs-client`・`yesand_docker-shared-tmp`
* **ネットワーク**: `yesand_default`

`-p <別のプロジェクト名>` と `ORCA_PORT` を指定すれば、通常環境と衝突させずに複数セットを並列起動できます。日常の操作はサービス名と `-u agent` を指定して行ってください（例：`docker compose -f docker/compose.yaml exec -u agent orca-yesand bash`、`docker exec` でコンテナ名を直接指定する場合は `yesand-orca-yesand-1` になります）。

### 1. ビルドと起動

リポジトリルート、または `docker/` ディレクトリから実行します。
ポートはローカルの Orca デスクトップ（既定 `6768`）と競合しないよう、既定で **`6769`** を使用します（`ORCA_PORT` で変更可能）。

`ORCA_PAIRING_ADDRESS` は接続元の範囲に合わせて指定してください：

* **同じ Mac 内からだけ接続**: `127.0.0.1`（DHCP 変更の影響を受けず最も安定）
* **同じ LAN 内の別端末からも接続**: `$(scutil --get LocalHostName).local`（Bonjour / mDNS で DHCP 変更に追従）
* **外出先など別ネットワークからも接続**: Tailscale MagicDNS（`<ホスト名>.<tailnet>.ts.net`）または Tailscale IP

```bash
cd docker
ORCA_PAIRING_ADDRESS=127.0.0.1 docker compose up --build -d --wait
```

※ `dind` サイドカーも同時に起動・ヘルスチェック完了まで待機するため、単体サービス（`orca-yesand` のみ）ではなく全サービスを対象に起動してください。

初回起動時に `/home/agent/yesand-config` へ `yesand init` を自動実行したい場合は `YESAND_AUTO_INIT=1` を付けて起動します。

```bash
ORCA_PAIRING_ADDRESS=127.0.0.1 YESAND_AUTO_INIT=1 docker compose up --build -d --wait
```

### 2. ペアリング URL / コードの確認と接続

```bash
docker compose logs -f
```

ログに表示されるペアリング URL／コードをローカルの Orca クライアント（**Add remote host → Remote server**）へ入力して接続します。
コンテナ固有の `ORCA_INSTANCE_ID`（`/home/agent/.config/yesand/orca-instance-id`）および `machine-id`（`/home/agent/.config/yesand/machine-id`）は永続ボリュームへ保存されるため、コンテナ再起動やイメージ再ビルド後もペアリングと資格情報ストアが維持されます。

---

## 初回セットアップ（Git・認証・運用定義の初期化）

認証情報や `~/.gitconfig` は永続ボリューム `/home/agent` に保存されるため、一度設定すればコンテナ再作成後も維持されます。

### ホスト Mac の Git 設定・`gh` 認証をそのまま引き継ぐ（おすすめ）

ホスト側から以下を実行すると、ホスト Mac の `git` ユーザー設定と `gh`（GitHub CLI）認証をコンテナ内へ一発でコピーできます。

```bash
# 1. ホスト Mac の git user.name / user.email をコンテナへコピー
docker compose -f docker/compose.yaml exec -u agent orca-yesand bash -c "
  git config --global user.name \"$(git config --global user.name)\"
  git config --global user.email \"$(git config --global user.email)\"
"

# 2. ホスト Mac の gh 認証トークンをコンテナへ引き渡す（macOS Keychain から安全に転送）
gh auth token | docker compose -f docker/compose.yaml exec -T -u agent orca-yesand gh auth login --with-token
docker compose -f docker/compose.yaml exec -u agent orca-yesand gh auth setup-git
docker compose -f docker/compose.yaml exec -u agent orca-yesand gh auth status
```

※ 権限を特定リポジトリだけに絞りたい場合は、`gh auth token` の代わりに GitHub の Fine-Grained PAT を `gh auth login --with-token` へ渡してください。

### コンテナ内での AI エージェント認証・`yesand` 初期化

コンテナ内へ非 root ユーザー `agent` でシェルに入り、利用する AI エージェント CLI の認証と `yesand` 運用定義の初期化を行います（エントリポイントが UID/GID 調整のため初期ユーザー `root` で起動するため、`docker compose exec` 時は `-u agent` を指定してください）。

```bash
docker compose -f docker/compose.yaml exec -u agent orca-yesand bash
```

コンテナ内で以下を実行します：

```bash
# 1. 各 CLI の認証（OAuth / ログイン方式を使う場合）
claude login
codex login
agy auth login   # 必要に応じて

# 2. 運用定義ディレクトリの初期化（YESAND_AUTO_INIT=1 を使っていない場合）
yesand init ~/yesand-config

# 3. 任意: rtk のグローバルフック登録（エージェントのトークン節約を有効にする場合）
rtk init -g
```

API キー方式で使う場合は、ホスト側の環境変数（`ANTHROPIC_API_KEY` / `OPENAI_API_KEY` / `GH_TOKEN`）を `docker compose` 起動時に渡すこともできます。

---

## Docker 環境での `nono`（Linux Landlock）の扱い

Docker の既定 seccomp プロファイルやホストカーネルの設定によっては、コンテナ内部からの Linux Landlock（`nono`）が動作しない場合があります。

* **Landlock が使える環境**: コンテナ隔離に加えて `nono` によるワーカー単位の最小権限隔離（二重防御）が有効になります（`no-new-privileges` 下でも動作します。なお、`nono --allow-cwd` は `/home/agent` 直下をカレントディレクトリにすると拒否ルールと重なり起動しないため、作業ディレクトリ配下で実行してください）。
* **Landlock がブロックされる環境**: コンテナ境界を外側の隔離層として利用し、運用定義ディレクトリの `config.yaml` で `nono.enabled: false` を設定して `nono` ラップを無効化できます（`PATH` ラッパーや `allowed_diff_paths`・ワークフロー検証は引き続き有効です）。

---

## Hermes Agent の制約

* Docker 公式 apt リポジトリから `docker-ce-cli` を導入済みで `dind` サイドカーへ接続できるため `docker` コマンド自体は利用可能です（ただし Hermes の `docker` 端末バックエンドとしての実機動作は未検証です）。
* ランタイム保護のため `HERMES_INSTALL_STATE_DIR` および `HERMES_DISABLE_LAZY_INSTALLS=1` を設定しており、実行時の依存追加（extras やプラグインの依存）はできません。追加が必要な場合は `Dockerfile` の `pm.build_env` の `--extra` を変更してイメージを再ビルドしてください。
* 公式イメージにある `HERMES_WRITE_SAFE_ROOT`（書き込み先を `/opt/data` に限定する設定）は、本構成では Hermes を作業ディレクトリでのコーディングに利用するため設定していません。
* 公式の起動処理のうちゲートウェイ向けの処理（デフォルトプラグイン事前導入、`api_server` キー生成、`HERMES_AUTH_JSON_BOOTSTRAP` 等の環境変数シード、UID 付け替え）は実行しません。

---

## カスタマイズ（ビルド引数・Compose 変数）

バージョンを固定・更新したい場合は `docker/compose.yaml` またはビルド引数／環境変数で指定できます。

| 引数・変数 | 既定値 | 用途 |
|---|---|---|
| `ORCA_VERSION` | `v1.4.279` | 取得する Orca `.deb` のリリースタグ |
| `CODEX_VERSION` | `latest` | 取得する `openai/codex` のリリースタグ（`latest` または `rust-vX.Y.Z`） |
| `CLAUDE_CODE_VERSION` | `latest` | `npm install -g` で導入する `@anthropic-ai/claude-code` のバージョン |
| `RTK_VERSION` | `latest` | 取得する `rtk-ai/rtk` のリリースタグ（例：`v1.3.0`、`latest` で最新版） |
| `HERMES_VERSION` | `v0.23.5` | 取得する `NousResearch/hermes-agent` のタグ（変更時は `HERMES_COMMIT` も同時に更新） |
| `HERMES_COMMIT` | `a428f5344f777ccafe389c79d5b09384abef1437` | `HERMES_VERSION` のソース照合に使うコミット SHA |
| `GO_VERSION` | `1.27.4` | ビルドおよび同梱する Go ツールチェーンのバージョン（パッチ番号まで指定） |
| `DIND_VERSION` | `29.10.1` | `dind` サイドカーに使う公式 `docker:<version>-dind` イメージのバージョン（Compose 変数） |
| `PUID` / `PGID` | 未指定時は `agent` の既定値（`1001` / `1001`） | ホスト側マウントディレクトリに合わせて起動時に `agent` ユーザーの UID/GID をマッピングする環境変数（例：`PUID=$(id -u) PGID=$(id -g)`、`0` は指定不可） |
| `SQLITE_AUTOCONF_VERSION` / `SQLITE_SHA256` | Hermes 公式 Dockerfile の固定値 | Hermes 用の SQLite ビルド指定（通常は変更不要） |
