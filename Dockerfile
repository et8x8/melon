# syntax=docker/dockerfile:1.7

# ==============================================================================
# Orca リモートサーバー
#
# 各ツールは公式インストール手順（またはプロジェクト公式コンテナイメージのビルド手順）に
# 従い、ランタイムイメージへ直接インストールする。
#
#   - runtime        : ubuntu:24.04（Orca、各種 CLI、Go ツールチェーン、AI エージェント、Nix）
#
# レイヤー順序: 重く変更頻度の低い手順（apt、SQLite、Nix、システムツール）を先に、
# 更新頻度の高い手順（AI エージェント CLI、最後に entrypoint）を後に配置し、
# 再ビルド時にキャッシュを最大限再利用できるようにする。
# ==============================================================================

ARG GO_VERSION=1.27.4
ARG UBUNTU_VERSION=24.04

# ------------------------------------------------------------------------------
# ランタイムイメージ（Ubuntu 24.04 LTS）
# ------------------------------------------------------------------------------
FROM ubuntu:${UBUNTU_VERSION} AS runtime

ENV DEBIAN_FRONTEND=noninteractive

ARG TARGETARCH
ARG GO_VERSION

# システムパッケージ:
#   - 一般的なランタイムツール
#   - Orca に必要な Electron/Chromium の共有ライブラリ
#   - Hermes Agent 公式 Dockerfile 由来の apt 依存関係
#     （runtime_base + sqlite_build ステージ。`docker-cli` は Debian 専用で
#     Ubuntu 24.04 には存在しないため除外）
RUN apt-get -o Acquire::Retries=3 update && apt-get -o Acquire::Retries=3 install -y --no-install-recommends \
    bash \
    build-essential \
    ca-certificates \
    cmake \
    curl \
    g++ \
    gcc \
    git \
    iputils-ping \
    jq \
    libatomic1 \
    libffi-dev \
    libolm-dev \
    make \
    openssh-client \
    procps \
    python-is-python3 \
    python3 \
    python3-dev \
    python3-venv \
    tar \
    tmux \
    unzip \
    wget \
    xvfb \
    xz-utils \
    libasound2t64 \
    libatk-bridge2.0-0t64 \
    libatk1.0-0t64 \
    libatspi2.0-0t64 \
    libcairo2 \
    libcups2t64 \
    libdbus-1-3 \
    libdrm2 \
    libgbm1 \
    libglib2.0-0t64 \
    libgtk-3-0t64 \
    libnspr4 \
    libnss3 \
    libpango-1.0-0 \
    libx11-6 \
    libx11-xcb1 \
    libxcb-dri3-0 \
    libxcb1 \
    libxcomposite1 \
    libxdamage1 \
    libxext6 \
    libxfixes3 \
    libxkbcommon0 \
    libxrandr2 \
    libxrender1 \
    libxss1 \
    libxtst6 \
    && rm -rf /var/lib/apt/lists/*

# Hermes Agent 用 SQLite（公式 Dockerfile の `sqlite_build` ステージをこの場でビルド）:
# ディストリビューション標準の SQLite にはアップストリームの WAL リセット破損バグがあるため、
# バージョン固定・チェックサム検証済みのビルドで libsqlite3.so.0 を置き換える。
#   https://github.com/NousResearch/hermes-agent/blob/main/Dockerfile
ARG SQLITE_AUTOCONF_VERSION=3530400
ARG SQLITE_SHA256=0e9483900e92cd5de8fd48d16bf9200145a61f7fd5be542a5ac81d8a9516eb9c
RUN set -eu; \
    (curl -fsSL --retry 1 --retry-all-errors --connect-timeout 15 --max-time 60 \
        -o /tmp/sqlite.tar.gz \
        "https://sqlite.org/2026/sqlite-autoconf-${SQLITE_AUTOCONF_VERSION}.tar.gz" || \
     curl -fsSL --retry 3 --retry-all-errors --connect-timeout 15 --max-time 120 \
        -o /tmp/sqlite.tar.gz \
        "https://sources.buildroot.net/sqlite/sqlite-autoconf-${SQLITE_AUTOCONF_VERSION}.tar.gz"); \
    printf '%s  %s\n' "${SQLITE_SHA256}" /tmp/sqlite.tar.gz > /tmp/sqlite.sha256; \
    sha256sum -c /tmp/sqlite.sha256; \
    tar -xzf /tmp/sqlite.tar.gz -C /tmp; \
    cd "/tmp/sqlite-autoconf-${SQLITE_AUTOCONF_VERSION}"; \
    CFLAGS="-O2 \
        -DSQLITE_ENABLE_FTS3 \
        -DSQLITE_ENABLE_FTS3_PARENTHESIS \
        -DSQLITE_ENABLE_FTS4 \
        -DSQLITE_ENABLE_FTS5 \
        -DSQLITE_ENABLE_RTREE \
        -DSQLITE_ENABLE_GEOPOLY \
        -DSQLITE_ENABLE_COLUMN_METADATA \
        -DSQLITE_ENABLE_UNLOCK_NOTIFY \
        -DSQLITE_ENABLE_DBSTAT_VTAB \
        -DSQLITE_ENABLE_DBPAGE_VTAB \
        -DSQLITE_ENABLE_MATH_FUNCTIONS \
        -DSQLITE_ENABLE_PREUPDATE_HOOK \
        -DSQLITE_ENABLE_SESSION \
        -DSQLITE_SECURE_DELETE \
        -DSQLITE_THREADSAFE=1 \
        -DSQLITE_MAX_VARIABLE_NUMBER=250000" \
        ./configure --prefix=/opt/sqlite-fixed --disable-static; \
    make -j"$(nproc)"; \
    make install; \
    cd /; \
    lib="$(cd /opt/sqlite-fixed/lib && ls libsqlite3.so.3.* | head -n1)"; \
    cp "/opt/sqlite-fixed/lib/${lib}" /usr/local/lib/; \
    ln -sf "${lib}" /usr/local/lib/libsqlite3.so.0; \
    ln -sf "${lib}" /usr/local/lib/libsqlite3.so; \
    printf '/usr/local/lib\n' > /etc/ld.so.conf.d/000-sqlite-fixed.conf; \
    ldconfig; \
    rm -rf /opt/sqlite-fixed /tmp/sqlite.tar.gz /tmp/sqlite.sha256 "/tmp/sqlite-autoconf-${SQLITE_AUTOCONF_VERSION}"; \
    python3 -c "import sqlite3, sys; \
v = sqlite3.sqlite_version_info; \
sys.exit(f'linked SQLite {sqlite3.sqlite_version} still has the WAL-reset bug') if v < (3, 51, 3) else None; \
db = sqlite3.connect(':memory:'); \
db.execute(\"CREATE VIRTUAL TABLE docs USING fts5(content, tokenize='trigram')\"); \
db.execute(\"INSERT INTO docs VALUES ('hermes')\"); \
sys.exit('SQLite FTS5 trigram self-test failed') if db.execute(\"SELECT count(*) FROM docs WHERE docs MATCH 'erm'\").fetchone()[0] != 1 else None; \
db.close()"

# 非 root の実行ユーザー `melon` と、devbox 用のシングルユーザー Nix ディレクトリ。
# /home/melon/orca/workspaces は Orca のデフォルトワークスペースディレクトリ（dind サイドカーと共有）。
RUN useradd --create-home --shell /bin/bash melon \
    && mkdir -p /home/melon/orca/workspaces /home/melon/.config/melon /nix /etc/nix \
    && printf 'experimental-features = nix-command flakes\nsandbox = false\n' > /etc/nix/nix.conf \
    && chown -R melon:melon /home/melon /nix

# シングルユーザーモードの Nix（公式手順: 非 root ユーザーで
# sh <(curl --proto '=https' --tlsv1.2 -L https://nixos.org/nix/install) --no-daemon を実行）。
# これにより root/systemd なしで `devbox` が動作する。重く変更頻度が低いため早い段階で実行する。
# 既存の /home/melon ボリュームを再利用しても `nix` が PATH 上に残るよう
# /nix/var/nix/profiles/default にリンクを張る。
#   https://nixos.org/download/
# 上記の `sandbox = false`: Docker のデフォルトプロファイルでは Nix ビルドサンドボックスが
# 必要とするユーザー名前空間が許可されていないため（NixOS wiki, Nix Installation Guide）。
USER melon
RUN curl --proto '=https' --tlsv1.2 -fsSL --retry 3 https://nixos.org/nix/install | sh -s -- --no-daemon \
    && mkdir -p /nix/var/nix/profiles \
    && ln -sfn "$(readlink -f /home/melon/.nix-profile)" /nix/var/nix/profiles/default
USER root

# Go ツールチェーン（公式手順: リリース tarball を /usr/local に展開）
#   https://go.dev/doc/install
RUN set -eux; \
    curl -fL --retry 3 -o /tmp/go.tar.gz \
      "https://go.dev/dl/go${GO_VERSION}.linux-${TARGETARCH}.tar.gz"; \
    rm -rf /usr/local/go && tar -C /usr/local -xzf /tmp/go.tar.gz; \
    rm -f /tmp/go.tar.gz; \
    /usr/local/go/bin/go version

# GitHub CLI（公式 apt リポジトリ）
#   https://github.com/cli/cli/blob/trunk/docs/install_linux.md
RUN set -eux; \
    mkdir -p -m 755 /etc/apt/keyrings; \
    out="$(mktemp)"; \
    wget -nv -O"${out}" https://cli.github.com/packages/githubcli-archive-keyring.gpg; \
    cat "${out}" | tee /etc/apt/keyrings/githubcli-archive-keyring.gpg > /dev/null; \
    rm -f "${out}"; \
    chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg; \
    mkdir -p -m 755 /etc/apt/sources.list.d; \
    echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" \
      | tee /etc/apt/sources.list.d/github-cli.list > /dev/null; \
    apt-get update; \
    apt-get install -y gh; \
    rm -rf /var/lib/apt/lists/*

# Docker CLI、Buildx、Compose プラグイン（公式 apt リポジトリ）。
# デーモンは compose.yaml の公式 `docker:dind` サイドカーを使用するため、
# docker-ce と containerd.io はここにはインストールしない。
#   https://docs.docker.com/engine/install/ubuntu/
RUN set -eux; \
    install -m 0755 -d /etc/apt/keyrings; \
    curl -fsSL --retry 3 https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc; \
    chmod a+r /etc/apt/keyrings/docker.asc; \
    printf '%s\n' \
      'Types: deb' \
      'URIs: https://download.docker.com/linux/ubuntu' \
      "Suites: $(. /etc/os-release && echo "${UBUNTU_CODENAME:-$VERSION_CODENAME}")" \
      'Components: stable' \
      "Architectures: $(dpkg --print-architecture)" \
      'Signed-By: /etc/apt/keyrings/docker.asc' \
      > /etc/apt/sources.list.d/docker.sources; \
    apt-get update; \
    apt-get install -y --no-install-recommends docker-ce-cli docker-buildx-plugin docker-compose-plugin; \
    rm -rf /var/lib/apt/lists/*; \
    docker --version; \
    docker buildx version; \
    docker compose version

# nono（公式手順: curl -fsSL https://nono.sh/install.sh | sh。NONO_INSTALL_DIR は
# インストーラーの公式インストール先変数）。リリースアーカイブの所有者（uid 1001、ここでは
# `melon` に相当）が root 展開時にも保持されるため、バイナリの所有者を root に戻す。
RUN set -eux; \
    NONO_INSTALL_DIR=/usr/local/bin sh -c 'curl -fsSL --retry 3 https://nono.sh/install.sh | sh'; \
    chown root:root /usr/local/bin/nono; \
    chmod 0755 /usr/local/bin/nono; \
    nono --version

# chezmoi（公式手順: sh -c "$(curl -fsLS get.chezmoi.io)" -- -b <インストール先>）
RUN set -eux; \
    sh -c "$(curl -fsLS --retry 3 https://get.chezmoi.io)" -- -b /usr/local/bin; \
    test -x /usr/local/bin/chezmoi

# devbox（公式手順: curl -fsSL https://get.jetify.com/devbox | bash。
# -f で対話的な確認プロンプトをスキップ）。インストールされるランチャーはモード 0711 の
# シェルスクリプトで、そのままでは root しか読み取り・実行できないため 0755 に変更して
# `melon` から実行できるようにする。初回実行時にユーザーごとに devbox バイナリを取得する。
RUN set -eux; \
    curl -fsSL --retry 3 https://get.jetify.com/devbox | bash -s -- -f; \
    chmod 0755 /usr/local/bin/devbox; \
    bash -n /usr/local/bin/devbox

# Orca（公式手順: Debian/Ubuntu で apt により .deb パッケージをインストール）
#   https://github.com/stablyai/orca/blob/main/docs/site/content/docs/install.mdx
ARG ORCA_VERSION=v1.4.279
RUN set -eux; \
    orca_deb="orca-ide_${ORCA_VERSION#v}_${TARGETARCH}.deb"; \
    curl -fL --retry 3 -o "/tmp/${orca_deb}" \
      "https://github.com/stablyai/orca/releases/download/${ORCA_VERSION}/${orca_deb}"; \
    apt-get update; \
    apt-get install -y "/tmp/${orca_deb}"; \
    rm -f "/tmp/${orca_deb}"; \
    rm -rf /var/lib/apt/lists/*; \
    test -x /opt/Orca/orca-ide; \
    test -x /usr/bin/orca-ide

# ------------------------------------------------------------------------------
# AI エージェント CLI（更新頻度が高いためシステムツールの後に配置）
# ------------------------------------------------------------------------------

# Hermes Agent: 公式イメージビルド（公式 Dockerfile の `runtime_base`、`python_deps`、
# `icons`、`frontend_build`、`webapp_build`、`runtime` ステージ、"Immutable install tree"）を
# このステージ内で順に実行する。s6-overlay、Bot Screen デスクトップ、/opt/data ユーザーは省略。
#   https://github.com/NousResearch/hermes-agent/blob/main/Dockerfile
#   https://github.com/NousResearch/hermes-agent/blob/main/website/docs/user-guide/docker.md
# /opt/hermes はイメージ層に置く root 所有・読み取り専用のランタイム（固定 venv、固定ツール、
# フロントエンド）であり、再ビルド時に必ず更新される。ユーザーデータ（設定、認証、セッション、
# メモリ）はボリューム上の HERMES_HOME に配置する。
ARG HERMES_VERSION=v0.23.5
ARG HERMES_COMMIT=a428f5344f777ccafe389c79d5b09384abef1437
ENV PYTHONUNBUFFERED=1 \
    PYTHONDONTWRITEBYTECODE=1 \
    PLAYWRIGHT_BROWSERS_PATH=/opt/hermes/tools \
    HERMES_RUNTIME_DIR=/opt/hermes/tools

# 固定リリースのソースを取得する。/opt/hermes-src には最終ソースコピー用の元のツリー
# （公式ビルドコンテキストの .dockerignore 適用後相当）を保持する。
# インストールスタンプは両ツリーの外に書き出し、公式ビルド（CI がビルドコンテキストに書き出し、
# runtime ステージの `COPY . .` でのみ取り込まれる）と同様に最終ソースコピー時のみ /opt/hermes へ
# 配置する。`docker` スタンプがあると PM がパッケージ済み PM ランタイムを要求するが、前段の
# ステップではまだステージングされていないためエラー（"packaged PM runtime is missing"）になる。
RUN set -eux; \
    git clone --depth 1 --branch "${HERMES_VERSION}" https://github.com/NousResearch/hermes-agent.git /opt/hermes-src; \
    test "$(git -C /opt/hermes-src rev-parse HEAD)" = "${HERMES_COMMIT}"; \
    cd /opt/hermes-src; \
    python3 scripts/write_install_stamp.py --output /opt/hermes-install-stamp.json \
      --commit "${HERMES_COMMIT}" --distribution docker --update-mechanism external --source local; \
    rm -f install-stamp.json; \
    rm -rf .git .github tests website; \
    mkdir -p /opt/hermes; \
    cp -a /opt/hermes-src/. /opt/hermes/

WORKDIR /opt/hermes

# runtime_base: pm/lock.json に従い固定ツールチェーンを /opt/hermes/tools へ配置
RUN set -eu; \
    python3 -c 'from pm import ensure; [ensure(name, explicit=True) for name in ("uv", "chromium", "npm", "ffmpeg", "ripgrep")]'; \
    python3 -c 'from pathlib import Path; from pm import installed_package; [Path("/usr/local/bin", command).symlink_to(installed_package(package).binary) for command, package in (("python3", "python"), ("node", "node"), ("npm", "npm"), ("ffmpeg", "ffmpeg"), ("rg", "ripgrep"))]; Path("/usr/local/bin/ffprobe").symlink_to(installed_package("ffmpeg").binary.with_name("ffprobe"))'; \
    ffmpeg -version >/dev/null; ffprobe -version >/dev/null; rg --version >/dev/null; \
    python3 -c 'import shutil; from pathlib import Path; from pm import env_for; Path("/usr/local/bin/npx").symlink_to(shutil.which("npx", path=env_for("npm", base_env={})["PATH"]))'; \
    node --version; npm --version; \
    browser_bin="$(python3 -c 'from pm import installed_package; print(installed_package("chromium").binary)')"; \
    test -n "$browser_bin"; \
    "$browser_bin" --version; \
    mkdir -p /etc/hermes; \
    printf '%s' "$browser_bin" > /etc/hermes/chromium-executable-path

# runtime_base: 常駐 PM ランタイム
RUN python3 -c 'from pathlib import Path; from pm import stage_manager_runtime; from scripts.bundles.payload import seal_pm_runtime; root = Path("/opt/hermes"); python = Path("/usr/local/bin/python3").resolve(); stage_manager_runtime(python=python, destination=root / "pm-runtime", project=root / "pm"); seal_pm_runtime(root, python)'

ENV HERMES_PYTHON=/usr/local/bin/python3 \
    CC=gcc \
    CXX=g++

# python_deps: 固定アプリケーション環境
RUN python3 -m pm.build_env --source /opt/hermes --python /usr/local/bin/python3 \
    --cache /opt/hermes/uv-cache \
    --out /opt/hermes/.venv --no-install-project --sealed --record-selection \
    --extra all --extra messaging --extra otlp --extra anthropic --extra bedrock \
    --extra azure-identity --extra matrix --extra google-chat --extra fal --extra documents

# icons、frontend_build、webapp_build: ソースの一時コピーと一時ツールストア上でビルドし、
# フロントエンド依存関係や pnpm がランタイムツリーに入らないようにして（公式の分離ステージと
# 同様）、成果物のみを残す。
RUN set -eu; \
    /opt/hermes/.venv/bin/python -I scripts/generate_icons.py --source /opt/hermes --out /tmp/hermes-icons; \
    export HERMES_RUNTIME_DIR=/tmp/hermes-build-tools; \
    mkdir -p /tmp/hermes-build-bin; \
    python3 -c 'from pathlib import Path; from pm import ensure, installed_package; ensure("pnpm", explicit=True); Path("/tmp/hermes-build-bin/pnpm").symlink_to(installed_package("pnpm").binary)'; \
    export PATH="/tmp/hermes-build-bin:${PATH}"; \
    pnpm --version; \
    cp -a /opt/hermes-src /tmp/hermes-frontend; \
    cd /tmp/hermes-frontend; \
    node scripts/build/node-deps.mjs --source /tmp/hermes-frontend --workspace ui-tui --workspace web; \
    mkdir -p /opt/products; \
    cp -RL node_modules/typescript /opt/products/typescript; \
    node scripts/build/tui.mjs --source /tmp/hermes-frontend --out /opt/products/tui; \
    node scripts/build/web.mjs --source /tmp/hermes-frontend --icons /tmp/hermes-icons --out /opt/products/web; \
    cp -a /opt/hermes-src /tmp/hermes-webapp; \
    cd /tmp/hermes-webapp; \
    node apps/desktop/scripts/build-webapp.mjs --deps-only; \
    node apps/desktop/scripts/build-webapp.mjs; \
    mkdir -p /opt/products/webapp; \
    cp -a apps/desktop/dist-webapp/. /opt/products/webapp/; \
    cd /opt/hermes; \
    rm -rf /tmp/hermes-frontend /tmp/hermes-webapp /tmp/hermes-icons /tmp/hermes-build-tools /tmp/hermes-build-bin /root/.local/share/pnpm /root/.cache/pnpm

# runtime: TypeScript、Photon サイドカー依存関係、フロントエンド成果物
RUN set -eu; \
    mkdir -p /opt/hermes/node_modules/.bin; \
    cp -a /opt/products/typescript /opt/hermes/node_modules/typescript; \
    ln -s ../typescript/bin/tsc /opt/hermes/node_modules/.bin/tsc; \
    cd plugins/platforms/photon/sidecar; \
    npm ci --no-audit --fetch-retries=5; \
    npm cache clean --force; \
    cd /opt/hermes; \
    mkdir -p /opt/hermes/ui-tui /opt/hermes/hermes_cli/web_dist /opt/hermes/apps/desktop/dist-webapp; \
    cp -a /opt/products/tui/. /opt/hermes/ui-tui/; \
    cp -a /opt/products/web/. /opt/hermes/hermes_cli/web_dist/; \
    cp -a /opt/products/webapp/. /opt/hermes/apps/desktop/dist-webapp/; \
    rm -rf /opt/products

# runtime: ソースコピー（成果物の後に `COPY . .` する場合と同様に元のツリーを優先）、
# 読み取り専用パーミッション、アセンブリ、exec シム、各種スタンプの設定
RUN set -eu; \
    cp -a /opt/hermes-src/. /opt/hermes/; \
    cp /opt/hermes-install-stamp.json /opt/hermes/install-stamp.json; \
    rm -rf /opt/hermes-src /opt/hermes-install-stamp.json; \
    chmod -R a+rX,go-w /opt/hermes; \
    /opt/hermes/.venv/bin/python -m docker.build_agent; \
    mkdir -p /opt/hermes/bin; \
    cp /opt/hermes/docker/hermes-exec-shim.sh /opt/hermes/bin/hermes; \
    chmod 0755 /opt/hermes /opt/hermes/bin/hermes; \
    printf 'docker\n' > /opt/hermes/.install_method; \
    if [ ! -f /opt/hermes/install-stamp.json ]; then \
        printf '{"schemaVersion":2,"commit":"0000000000000000000000000000000000000000","distribution":"docker","source":"fallback","updateMechanism":"external"}\n' \
            > /opt/hermes/install-stamp.json; \
    fi; \
    python3 -c 'import json; from pathlib import Path; path = Path("/opt/hermes/install-stamp.json"); stamp = json.loads(path.read_text()); stamp["pmRuntime"] = "/opt/hermes/pm-runtime"; path.write_text(json.dumps(stamp) + "\n")'; \
    mkdir -p /etc/hermes; \
    python3 -c 'import json, pathlib, tomllib; project = tomllib.loads(pathlib.Path("/opt/hermes/pyproject.toml").read_text(encoding="utf-8"))["project"]; stamp = json.loads(pathlib.Path("/opt/hermes/install-stamp.json").read_text(encoding="utf-8")); commit = stamp.get("commit"); revision = commit if commit and set(commit) != {"0"} else None; marker = pathlib.Path("/etc/hermes/image-provenance.json"); marker.write_text(json.dumps({"schema": 1, "deployment_kind": "image", "manager": "docker", "image": "nousresearch/hermes-agent", "version": project["version"], "revision": revision}, sort_keys=True, separators=(",", ":")) + "\n", encoding="utf-8"); marker.chmod(0o444)'; \
    chmod 0644 /opt/hermes/tools/facts.json; \
    rm -f /opt/hermes/.venv/.lock /opt/hermes/pm-runtime/.lock; \
    find /opt/hermes/uv-cache ! -type l -perm -0002 -exec chmod o-w {} +; \
    for cmd in hermes-acp hermes-agent; do \
        if [ -x "/opt/hermes/.venv/bin/${cmd}" ]; then ln -sfn "/opt/hermes/.venv/bin/${cmd}" "/usr/local/bin/${cmd}"; fi; \
    done; \
    HERMES_DOCKER_EXEC_AS_ROOT=1 HERMES_HOME=/tmp/hermes-build-home /opt/hermes/bin/hermes --version; \
    rm -rf /tmp/hermes-build-home /root/.hermes

# ビルドヘルパーはシステム Python を使用したが、Hermes の子プロセスには固定ランタイムが必要。
# HERMES_HOME（ユーザーデータ）は /home/melon ボリューム上にあり、entrypoint がシードする。
# ボリュームに置くのはユーザーデータのみとし、ランタイムは再ビルドで更新する:
#   HERMES_INSTALL_STATE_DIR: すべての Hermes プロセスに対する install-state フォルダを指定する
#     （pm/environments.py の named_install_state_dir）。これにより Hermes はデータボリューム上に
#     記録された依存関係環境ではなく /opt/hermes 同梱の固定環境を選択し、明示的インストールを
#     含め新規構築を拒否する（refuse_dependency_change）。このフォルダはロック／マーカーのみを
#     保持し、ボリューム外に配置して所有者を `melon` にする。
#   HERMES_DISABLE_LAZY_INSTALLS: オンデマンドインストールを停止する公式イメージのスイッチ。
ENV HERMES_PYTHON=/opt/hermes/.venv/bin/python \
    HERMES_WEB_DIST=/opt/hermes/hermes_cli/web_dist \
    HERMES_TUI_DIR=/opt/hermes/ui-tui \
    HERMES_HOME=/home/melon/.hermes \
    HERMES_INSTALL_STATE_DIR=/var/lib/hermes-install-state \
    HERMES_DISABLE_LAZY_INSTALLS=1
RUN install -d -o melon -g melon -m 0700 /var/lib/hermes-install-state

WORKDIR /

# Antigravity CLI（公式手順: curl -fsSL https://antigravity.google/cli/install.sh | bash。
# --dir はインストーラーの公式カスタムインストール先オプション）
RUN set -eux; \
    mkdir -p /opt/agents/bin; \
    bash -c 'curl -fsSL --retry 3 https://antigravity.google/cli/install.sh | bash -s -- --dir /opt/agents/bin'; \
    rm -rf /root/.cache/antigravity; \
    chmod -R a+rX /opt/agents; \
    ln -sfn /opt/agents/bin/agy /usr/local/bin/agy; \
    test -x /usr/local/bin/agy

# Claude Code（公式 devcontainer イメージのビルド手順: npm install -g
# @anthropic-ai/claude-code。NPM_CONFIG_PREFIX は Node インストール先の外に設定）
#   https://github.com/anthropics/claude-code/blob/main/.devcontainer/Dockerfile
# npm/node は Hermes のツールストア（/usr/local/bin）の固定版を使用する。
# npm 12 では `allow-scripts` に指定したパッケージのみインストールスクリプトが実行される。
# 本パッケージの postinstall は bin/claude.exe スタブをネイティブバイナリで置き換えるため、
# ここで許可している。
ARG CLAUDE_CODE_VERSION=latest
RUN set -eux; \
    NPM_CONFIG_PREFIX=/opt/agents/npm-global npm install -g \
      --allow-scripts=@anthropic-ai/claude-code \
      "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}"; \
    npm cache clean --force; \
    chmod -R a+rX /opt/agents; \
    ln -sfn /opt/agents/npm-global/bin/claude /usr/local/bin/claude; \
    HOME=/tmp/claude-build-home claude --version; \
    rm -rf /tmp/claude-build-home

# Codex CLI（公式手順: curl -fsSL https://chatgpt.com/codex/install.sh | sh。
# CODEX_NON_INTERACTIVE / CODEX_RELEASE / CODEX_HOME / CODEX_INSTALL_DIR は
# インストーラーがサポートする変数。パッケージは /opt/agents/.codex に配置し、
# 実行時の `melon` ユーザーの CODEX_HOME はデフォルトの ~/.codex のままとする）
ARG CODEX_VERSION=latest
RUN set -eux; \
    CODEX_NON_INTERACTIVE=1 \
    CODEX_RELEASE="${CODEX_VERSION}" \
    CODEX_HOME=/opt/agents/.codex \
    CODEX_INSTALL_DIR=/usr/local/bin \
    sh -c 'curl -fsSL --retry 3 https://chatgpt.com/codex/install.sh | sh'; \
    chown -R root:root /opt/agents/.codex; \
    chmod -R a+rX,go-w /opt/agents; \
    codex --version

# rtk（公式手順: curl -fsSL https://raw.githubusercontent.com/rtk-ai/rtk/refs/heads/master/install.sh | sh。
# RTK_INSTALL_DIR / RTK_VERSION はインストーラーの変数であり、リリースのチェックサム検証も行われる）。
# バイナリのみをインストールし、`rtk init` はユーザーに委ねる。
#   https://github.com/rtk-ai/rtk
ARG RTK_VERSION=latest
RUN set -eux; \
    if [ "${RTK_VERSION}" = latest ]; then rtk_version=; else rtk_version="${RTK_VERSION}"; fi; \
    RTK_INSTALL_DIR=/usr/local/bin RTK_VERSION="${rtk_version}" \
      sh -c 'curl -fsSL --retry 3 https://raw.githubusercontent.com/rtk-ai/rtk/refs/heads/master/install.sh | sh'; \
    chown root:root /usr/local/bin/rtk; \
    chmod 0755 /usr/local/bin/rtk; \
    rtk --version

# /home/melon ボリューム上に保持する machine-id。apt レイヤー（dbus）がランダムな
# /etc/machine-id をイメージ内に焼き込むため、そのレイヤーを再ビルドするたびに値が変わっていた。
# Orca（orcad）はデータルート（/home/melon/.config/orca）のインスタンスロックに machine-id を
# 記録し、認証情報キーもそれに紐づけるため、ID が変わると前コンテナのロックを別マシンが保持中と
# みなして起動を拒否する。entrypoint がボリュームごとに 1 度だけ作成するファイルへリンクを張る
# ことで、machine-id が対応する Orca データと同じ寿命を持つようにする。
RUN set -eux; \
    rm -f /etc/machine-id /var/lib/dbus/machine-id; \
    ln -s /home/melon/.config/melon/machine-id /etc/machine-id; \
    mkdir -p /var/lib/dbus; \
    ln -s /etc/machine-id /var/lib/dbus/machine-id; \
    test "$(readlink /etc/machine-id)" = /home/melon/.config/melon/machine-id

# ------------------------------------------------------------------------------
# Entrypoint（本リポジトリとともに変更されるため最後に配置）
# ------------------------------------------------------------------------------
COPY --chown=root:root entrypoint.sh /usr/local/bin/melon-entrypoint.sh
# イメージ層のツールは root:root 所有かつグループ／その他に書き込み不可に保つ（改ざん耐性）。
# いずれかのインストーラーがそれに反するファイルを残していた場合はビルドを失敗させる。
# /usr/local/share/fonts は Ubuntu 標準の root:staff 2775 ディレクトリ（base-files）。
RUN set -eu; \
    chmod 0755 /usr/local/bin/melon-entrypoint.sh; \
    bad="$(find /usr/local /opt /usr/libexec/docker ! -type l ! -path /usr/local/share/fonts \
      \( ! -user root -o ! -group root -o -perm -0020 -o -perm -0002 \) -print | head -n 20)"; \
    if [ -n "${bad}" ]; then printf 'not root:root or group/other-writable:\n%s\n' "${bad}" >&2; exit 1; fi

# entrypoint は `melon` を PUID / PGID に対応付けるためだけに root で起動し、
# 他の処理を実行する前に setpriv で `melon` へ権限を落とす（entrypoint.sh を参照）。
USER root
WORKDIR /home/melon

# PATH: システムおよびイメージ層（root 所有）のディレクトリを先頭に置き、
# `melon` が書き込み可能なディレクトリ（Nix プロファイル、ボリューム上の ~/.local/bin）を
# 末尾に置くことで、同名のコマンドが常にイメージ側のものに解決されるようにする
# （entrypoint を経由しない root での `docker exec` を含む）。
ENV PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/opt/hermes/bin:/opt/Orca/resources/bin:/usr/local/go/bin:/home/melon/.nix-profile/bin:/nix/var/nix/profiles/default/bin:/home/melon/.local/bin" \
    NIX_SSL_CERT_FILE="/etc/ssl/certs/ca-certificates.crt" \
    GOPATH="/home/melon/go" \
    LIBGL_ALWAYS_SOFTWARE=1 \
    ELECTRON_DISABLE_SANDBOX=1 \
    ORCA_PORT=6768 \
    ORCA_BIND=0.0.0.0

EXPOSE 6768

ENTRYPOINT ["/usr/local/bin/melon-entrypoint.sh"]
