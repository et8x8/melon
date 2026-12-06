# syntax=docker/dockerfile:1.7

# ==============================================================================
# Orca リモートサーバー
#
# 各ツールは公式インストール手順（またはプロジェクト公式コンテナイメージのビルド手順）に
# 従い、ランタイムイメージへ直接インストールする。
#
#   - runtime        : ubuntu:24.04（Orca、各種 CLI、AI エージェント、Nix）
#
# レイヤー順序: 重く変更頻度の低い手順（apt、Nix、システムツール）を先に、
# 更新頻度の高い手順（AI エージェント CLI、最後に entrypoint）を後に配置し、
# 再ビルド時にキャッシュを最大限再利用できるようにする。
# ==============================================================================

ARG UBUNTU_VERSION=24.04

# ------------------------------------------------------------------------------
# ランタイムイメージ（Ubuntu 24.04 LTS）
# ------------------------------------------------------------------------------
FROM ubuntu:${UBUNTU_VERSION} AS runtime

ENV DEBIAN_FRONTEND=noninteractive

# タイムゾーン: 既定は日本時間（Asia/Tokyo）。
# システム全体の既定として /etc/localtime と /etc/timezone を下の apt レイヤーで設定し、
# TZ でも同じ値を明示する。実行時は環境変数 TZ（例: docker run -e TZ=UTC、compose の
# environment）で上書きできる。TZ を参照しないプログラムは /etc/localtime（Asia/Tokyo）に従う。
ENV TZ=Asia/Tokyo

ARG TARGETARCH

# システムパッケージ:
#   - 一般的なランタイムツール
#   - tzdata（タイムゾーンデータ。インストール後に /etc/localtime と /etc/timezone を TZ に合わせる）
#   - Orca に必要な Electron/Chromium の共有ライブラリ
RUN apt-get -o Acquire::Retries=3 update && apt-get -o Acquire::Retries=3 install -y --no-install-recommends \
    bash \
    build-essential \
    ca-certificates \
    cmake \
    curl \
    ffmpeg \
    g++ \
    gcc \
    git \
    iputils-ping \
    jq \
    libatomic1 \
    libffi-dev \
    make \
    openssh-client \
    procps \
    python-is-python3 \
    python3 \
    python3-dev \
    python3-venv \
    ripgrep \
    tar \
    tmux \
    tzdata \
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
    && test -f "/usr/share/zoneinfo/${TZ}" \
    && ln -sfn "/usr/share/zoneinfo/${TZ}" /etc/localtime \
    && printf '%s\n' "${TZ}" > /etc/timezone \
    && rm -rf /var/lib/apt/lists/*

# 非 root の実行ユーザー `melon` と、devbox 用のシングルユーザー Nix ディレクトリ。
# /home/melon/orca/workspaces は Orca のデフォルトワークスペースディレクトリ（dind サイドカーと共有）。
# ベースイメージの `ubuntu`（UID / GID 1000）は、PUID / PGID=1000 を `melon` に割り当てたときに
# ID が重ならないよう削除する。`melon` の既定の UID / GID は従来どおり 1001 / 1001 とする。
RUN userdel --remove ubuntu \
    && groupadd --gid 1001 melon \
    && useradd --uid 1001 --gid melon --create-home --shell /bin/bash melon \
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
ARG ORCA_VERSION=v1.4.291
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

# Claude Code の導入に使用する Node.js と npm を公式配布元から取得する。
ARG NODE_VERSION=26.12.1
ARG NPM_VERSION=12.2.2
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) node_arch=x64 ;; \
      arm64) node_arch=arm64 ;; \
      *) printf 'Unsupported Node.js architecture: %s\n' "${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    archive="node-v${NODE_VERSION}-linux-${node_arch}.tar.xz"; \
    release="https://nodejs.org/dist/v${NODE_VERSION}"; \
    download_dir="$(mktemp -d)"; \
    curl -fsSL --retry 3 -o "${download_dir}/${archive}" "${release}/${archive}"; \
    curl -fsSL --retry 3 -o "${download_dir}/SHASUMS256.txt" "${release}/SHASUMS256.txt"; \
    (cd "${download_dir}" && grep -F "  ${archive}" SHASUMS256.txt | sha256sum -c -); \
    tar -xJf "${download_dir}/${archive}" -C /usr/local --strip-components=1 --no-same-owner --no-same-permissions; \
    rm -rf "${download_dir}"; \
    npm install -g "npm@${NPM_VERSION}"; \
    npm cache clean --force; \
    test "$(node --version)" = "v${NODE_VERSION}"; \
    test "$(npm --version)" = "${NPM_VERSION}"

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
# npm 12 では `allow-scripts` に指定したパッケージのみインストールスクリプトが実行される。
# 本パッケージの postinstall は bin/claude.exe スタブをネイティブバイナリで置き換えるため、
# ここで許可している。
ARG CLAUDE_CODE_VERSION=2.1.332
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
# 実行時の `melon` ユーザーの CODEX_HOME はデフォルトの ~/.codex のままとする。
# `melon` から読み取り・実行できるよう、最後にアクセス権を付与する）
ARG CODEX_VERSION=rust-v0.174.0
RUN set -eux; \
    CODEX_NON_INTERACTIVE=1 \
    CODEX_RELEASE="${CODEX_VERSION}" \
    CODEX_HOME=/opt/agents/.codex \
    CODEX_INSTALL_DIR=/usr/local/bin \
    sh -c 'curl -fsSL --retry 3 https://chatgpt.com/codex/install.sh | sh'; \
    chmod -R a+rX /opt/agents; \
    codex --version

# OpenCode（OpenCode 2 系。公式 GitHub リリースのビルド済みバイナリを SHA256SUMS で検証して配置する）
#   https://opencode.ai/v2/docs
#   https://github.com/anomalyco/opencode/releases
# 公式インストーラーや npm パッケージ（@opencode/cli）の postinstall は、x64 ではビルドホストの
# /proc/cpuinfo の AVX2 の有無で配置するバイナリを選ぶ。AVX2 対応ホストでビルドしたイメージが
# AVX2 非対応の CPU で起動できなくならないよう、amd64 では CPU 機能に依存しない baseline 版を、
# arm64 では arm64 版を TARGETARCH で明示的に選ぶ（いずれも glibc 版）。
# `opencode2` は Orca が OpenCode 2 の起動に使うコマンド名で、公式インストーラー・npm パッケージと
# 同様に同じバイナリを指す。
ARG OPENCODE_VERSION=2.4.5
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) opencode_target=linux-x64-baseline ;; \
      arm64) opencode_target=linux-arm64 ;; \
      *) printf 'Unsupported OpenCode architecture: %s\n' "${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    archive="opencode-${opencode_target}.tar.gz"; \
    release="https://github.com/anomalyco/opencode/releases/download/v${OPENCODE_VERSION}"; \
    download_dir="$(mktemp -d)"; \
    curl -fsSL --retry 3 -o "${download_dir}/${archive}" "${release}/${archive}"; \
    curl -fsSL --retry 3 -o "${download_dir}/SHA256SUMS" "${release}/SHA256SUMS"; \
    (cd "${download_dir}" && grep -F "  ${archive}" SHA256SUMS | sha256sum -c -); \
    mkdir -p /opt/agents/opencode/bin; \
    tar -xzf "${download_dir}/${archive}" -C /opt/agents/opencode/bin --no-same-owner opencode; \
    rm -rf "${download_dir}"; \
    chmod 0755 /opt/agents/opencode/bin/opencode; \
    chmod -R a+rX /opt/agents; \
    ln -sfn /opt/agents/opencode/bin/opencode /usr/local/bin/opencode; \
    ln -sfn /opt/agents/opencode/bin/opencode /usr/local/bin/opencode2; \
    test "$(HOME=/tmp/opencode-build-home opencode --version)" = "opencode v${OPENCODE_VERSION}"; \
    test "$(HOME=/tmp/opencode-build-home opencode2 --version)" = "opencode v${OPENCODE_VERSION}"; \
    rm -rf /tmp/opencode-build-home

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
COPY --chmod=0755 entrypoint.sh /usr/local/bin/melon-entrypoint.sh

# entrypoint は `melon` を PUID / PGID に対応付けるためだけに root で起動し、
# 他の処理を実行する前に setpriv で `melon` へ権限を落とす（entrypoint.sh を参照）。
USER root
WORKDIR /home/melon

# PATH: イメージに組み込んだツールのディレクトリを先頭に置き、`melon` が追加するツールの
# ディレクトリ（Nix プロファイル、ボリューム上の ~/.local/bin）を末尾に置く。
ENV PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/opt/Orca/resources/bin:/home/melon/.nix-profile/bin:/nix/var/nix/profiles/default/bin:/home/melon/.local/bin" \
    NIX_SSL_CERT_FILE="/etc/ssl/certs/ca-certificates.crt" \
    LIBGL_ALWAYS_SOFTWARE=1 \
    ELECTRON_DISABLE_SANDBOX=1 \
    ORCA_PORT=6768 \
    ORCA_BIND=0.0.0.0

EXPOSE 6768

ENTRYPOINT ["/usr/local/bin/melon-entrypoint.sh"]
