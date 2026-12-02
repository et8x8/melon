# syntax=docker/dockerfile:1.7

# ==============================================================================
# yesand + Orca Remote Server
#
# Only the `yesand` build uses a separate stage. Every other tool is installed
# directly in the runtime image with its official install procedure (or the
# procedure of the project's official container image build).
#
#   - yesand-builder : golang (static stripped `yesand` binary)
#   - runtime        : ubuntu:24.04 (Orca, CLIs, Go toolchain, AI agents, Nix)
#
# Layer order: heavy, rarely changing steps first (apt, SQLite, Nix, system
# tools), frequently updated steps last (AI agent CLIs, then `yesand` and the
# entrypoint) so that rebuilds reuse as much of the cache as possible.
# ==============================================================================

ARG GO_VERSION=1.27.4
ARG UBUNTU_VERSION=24.04

# ------------------------------------------------------------------------------
# Stage 1: Build `yesand` static binary
# ------------------------------------------------------------------------------
FROM golang:${GO_VERSION} AS yesand-builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
COPY templates ./templates

RUN CGO_ENABLED=0 go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /out/yesand \
    ./cmd/yesand

# ------------------------------------------------------------------------------
# Stage 2: Runtime Image (Ubuntu 24.04 LTS)
# ------------------------------------------------------------------------------
FROM ubuntu:${UBUNTU_VERSION} AS runtime

ENV DEBIAN_FRONTEND=noninteractive

ARG TARGETARCH
ARG GO_VERSION

# System packages:
#   - common runtime tools
#   - Electron/Chromium shared libraries required by Orca
#   - Hermes Agent's apt dependencies from its official Dockerfile
#     (runtime_base + sqlite_build stages; `docker-cli` is Debian-only and
#     not available on Ubuntu 24.04, so it is omitted)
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

# SQLite for Hermes Agent (official Dockerfile `sqlite_build` stage, built in
# place): the distro SQLite has the upstream WAL-reset corruption bug, so a
# pinned, checksum-verified build replaces libsqlite3.so.0.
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

# Non-root runtime user `agent` and the single-user Nix directory for devbox.
# /home/agent/orca/workspaces is Orca's default workspace directory (shared
# with the dind sidecar).
RUN useradd --create-home --shell /bin/bash agent \
    && mkdir -p /home/agent/orca/workspaces /home/agent/yesand-config /home/agent/.config/yesand /nix /etc/nix \
    && printf 'experimental-features = nix-command flakes\nsandbox = false\n' > /etc/nix/nix.conf \
    && chown -R agent:agent /home/agent /nix

# Nix in single-user mode (official: sh <(curl --proto '=https' --tlsv1.2 -L
# https://nixos.org/nix/install) --no-daemon, run as the non-root user) so
# `devbox` works without root/systemd. Heavy and rarely changing, so it runs
# early. /nix/var/nix/profiles/default is linked so `nix` stays on PATH even
# when an existing /home/agent volume is reused.
#   https://nixos.org/download/
# `sandbox = false` (above): Docker's default profile does not allow the user
# namespaces the Nix build sandbox needs (NixOS wiki, Nix Installation Guide).
USER agent
RUN curl --proto '=https' --tlsv1.2 -fsSL --retry 3 https://nixos.org/nix/install | sh -s -- --no-daemon \
    && mkdir -p /nix/var/nix/profiles \
    && ln -sfn "$(readlink -f /home/agent/.nix-profile)" /nix/var/nix/profiles/default
USER root

# Go toolchain (official: extract the release tarball into /usr/local)
#   https://go.dev/doc/install
RUN set -eux; \
    curl -fL --retry 3 -o /tmp/go.tar.gz \
      "https://go.dev/dl/go${GO_VERSION}.linux-${TARGETARCH}.tar.gz"; \
    rm -rf /usr/local/go && tar -C /usr/local -xzf /tmp/go.tar.gz; \
    rm -f /tmp/go.tar.gz; \
    /usr/local/go/bin/go version

# GitHub CLI (official apt repository)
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

# Docker CLI, Buildx and Compose plugins (official apt repository). The daemon
# is the official `docker:dind` sidecar in compose.yaml, so docker-ce and
# containerd.io are not installed here.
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

# nono (official: curl -fsSL https://nono.sh/install.sh | sh; NONO_INSTALL_DIR
# is the installer's documented install-location variable). The release
# archive's owner (uid 1001, which is `agent` here) survives extraction as
# root, so the binary is handed back to root.
RUN set -eux; \
    NONO_INSTALL_DIR=/usr/local/bin sh -c 'curl -fsSL --retry 3 https://nono.sh/install.sh | sh'; \
    chown root:root /usr/local/bin/nono; \
    chmod 0755 /usr/local/bin/nono; \
    nono --version

# chezmoi (official: sh -c "$(curl -fsLS get.chezmoi.io)" -- -b <install-dir>)
RUN set -eux; \
    sh -c "$(curl -fsLS --retry 3 https://get.chezmoi.io)" -- -b /usr/local/bin; \
    test -x /usr/local/bin/chezmoi

# devbox (official: curl -fsSL https://get.jetify.com/devbox | bash;
# -f skips the interactive confirmation prompt). The installed launcher is a
# shell script written with mode 0711, which only root can read and so run;
# 0755 lets `agent` run it. It downloads the devbox binary per user on first use.
RUN set -eux; \
    curl -fsSL --retry 3 https://get.jetify.com/devbox | bash -s -- -f; \
    chmod 0755 /usr/local/bin/devbox; \
    bash -n /usr/local/bin/devbox

# Orca (official: .deb package installed with apt on Debian/Ubuntu)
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
# AI agent CLIs (updated often, so after the system tools)
# ------------------------------------------------------------------------------

# Hermes Agent: the official image build (the `runtime_base`, `python_deps`,
# `icons`, `frontend_build`, `webapp_build` and `runtime` stages of the
# official Dockerfile, "Immutable install tree") run in order in this stage.
# s6-overlay, the Bot Screen desktop and the /opt/data user are left out.
#   https://github.com/NousResearch/hermes-agent/blob/main/Dockerfile
#   https://github.com/NousResearch/hermes-agent/blob/main/website/docs/user-guide/docker.md
# /opt/hermes is the root-owned, read-only runtime (sealed venv, pinned tools,
# frontends) in the image layer, so a rebuild always updates it. User data
# (config, auth, sessions, memories) lives in HERMES_HOME on the volume.
ARG HERMES_VERSION=v0.23.5
ARG HERMES_COMMIT=a428f5344f777ccafe389c79d5b09384abef1437
ENV PYTHONUNBUFFERED=1 \
    PYTHONDONTWRITEBYTECODE=1 \
    PLAYWRIGHT_BROWSERS_PATH=/opt/hermes/tools \
    HERMES_RUNTIME_DIR=/opt/hermes/tools

# Source at the pinned release. /opt/hermes-src keeps the pristine tree (the
# official build context after .dockerignore) for the final source copy.
# The install stamp is written outside both trees and enters /opt/hermes only
# with the final source copy, as in the official build (CI writes it into the
# build context, which only the runtime stage's `COPY . .` brings in): a
# `docker` stamp makes PM require the packaged PM runtime, which the earlier
# steps have not staged yet ("packaged PM runtime is missing").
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

# runtime_base: pinned toolchain from pm/lock.json into /opt/hermes/tools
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

# runtime_base: resident PM runtime
RUN python3 -c 'from pathlib import Path; from pm import stage_manager_runtime; from scripts.bundles.payload import seal_pm_runtime; root = Path("/opt/hermes"); python = Path("/usr/local/bin/python3").resolve(); stage_manager_runtime(python=python, destination=root / "pm-runtime", project=root / "pm"); seal_pm_runtime(root, python)'

ENV HERMES_PYTHON=/usr/local/bin/python3 \
    CC=gcc \
    CXX=g++

# python_deps: sealed application environment
RUN python3 -m pm.build_env --source /opt/hermes --python /usr/local/bin/python3 \
    --cache /opt/hermes/uv-cache \
    --out /opt/hermes/.venv --no-install-project --sealed --record-selection \
    --extra all --extra messaging --extra otlp --extra anthropic --extra bedrock \
    --extra azure-identity --extra matrix --extra google-chat --extra fal --extra documents

# icons, frontend_build and webapp_build: built in scratch copies of the source
# with a scratch tool store, so frontend dependencies and pnpm never enter the
# runtime tree (as in the official separate stages); only the products are kept.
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

# runtime: TypeScript, the Photon sidecar dependencies and the frontend products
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

# runtime: source copy (the pristine tree wins over the products, as `COPY . .`
# does after them), read-only permissions, assembly, exec shim and stamps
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

# Build helpers used the system Python; Hermes' children need the sealed runtime.
# HERMES_HOME (user data) is on the /home/agent volume; the entrypoint seeds it.
# Only user data belongs on the volume; the runtime is updated by rebuilds:
#   HERMES_INSTALL_STATE_DIR: names the install-state folder for every Hermes
#     process (pm/environments.py named_install_state_dir). Hermes then selects
#     the sealed environment shipped in /opt/hermes, never a dependency
#     environment recorded on the data volume, and refuses to build one
#     (refuse_dependency_change), explicit installs included. The folder only
#     holds locks/markers; it is outside the volume and owned by `agent`.
#   HERMES_DISABLE_LAZY_INSTALLS: the official image's switch that stops
#     on-demand installs.
ENV HERMES_PYTHON=/opt/hermes/.venv/bin/python \
    HERMES_WEB_DIST=/opt/hermes/hermes_cli/web_dist \
    HERMES_TUI_DIR=/opt/hermes/ui-tui \
    HERMES_HOME=/home/agent/.hermes \
    HERMES_INSTALL_STATE_DIR=/var/lib/hermes-install-state \
    HERMES_DISABLE_LAZY_INSTALLS=1
RUN install -d -o agent -g agent -m 0700 /var/lib/hermes-install-state

WORKDIR /

# Antigravity CLI (official: curl -fsSL https://antigravity.google/cli/install.sh | bash;
# --dir is the installer's documented custom install directory option)
RUN set -eux; \
    mkdir -p /opt/agents/bin; \
    bash -c 'curl -fsSL --retry 3 https://antigravity.google/cli/install.sh | bash -s -- --dir /opt/agents/bin'; \
    rm -rf /root/.cache/antigravity; \
    chmod -R a+rX /opt/agents; \
    ln -sfn /opt/agents/bin/agy /usr/local/bin/agy; \
    test -x /usr/local/bin/agy

# Claude Code (official devcontainer image build: npm install -g
# @anthropic-ai/claude-code, with NPM_CONFIG_PREFIX outside the Node install)
#   https://github.com/anthropics/claude-code/blob/main/.devcontainer/Dockerfile
# npm/node are the pinned ones from the Hermes tool store (/usr/local/bin).
# npm 12 runs install scripts only for packages named in `allow-scripts`; the
# package's postinstall puts the native binary in place of its bin/claude.exe
# stub, so it is allowed here.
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

# Codex CLI (official: curl -fsSL https://chatgpt.com/codex/install.sh | sh;
# CODEX_NON_INTERACTIVE / CODEX_RELEASE / CODEX_HOME / CODEX_INSTALL_DIR are
# the installer's supported variables. The package lives in /opt/agents/.codex;
# the runtime CODEX_HOME of the `agent` user stays the default ~/.codex.)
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

# rtk (official: curl -fsSL https://raw.githubusercontent.com/rtk-ai/rtk/refs/heads/master/install.sh | sh;
# RTK_INSTALL_DIR / RTK_VERSION are the installer's variables; it verifies the
# release checksum). Only the binary is installed; `rtk init` is left to the user.
#   https://github.com/rtk-ai/rtk
ARG RTK_VERSION=latest
RUN set -eux; \
    if [ "${RTK_VERSION}" = latest ]; then rtk_version=; else rtk_version="${RTK_VERSION}"; fi; \
    RTK_INSTALL_DIR=/usr/local/bin RTK_VERSION="${rtk_version}" \
      sh -c 'curl -fsSL --retry 3 https://raw.githubusercontent.com/rtk-ai/rtk/refs/heads/master/install.sh | sh'; \
    chown root:root /usr/local/bin/rtk; \
    chmod 0755 /usr/local/bin/rtk; \
    rtk --version

# Machine id kept on the /home/agent volume. The apt layer (dbus) bakes a random
# /etc/machine-id into the image, so it changed on every rebuild of that layer.
# Orca (orcad) records the machine id in the instance lock of its data root
# (/home/agent/.config/orca) and binds its credential key to it: with a new id
# it treats the lock left by the previous container as held by another machine
# and refuses to start. The links point at a file the entrypoint creates once
# per volume, so the id lives as long as the Orca data it belongs to.
RUN set -eux; \
    rm -f /etc/machine-id /var/lib/dbus/machine-id; \
    ln -s /home/agent/.config/yesand/machine-id /etc/machine-id; \
    mkdir -p /var/lib/dbus; \
    ln -s /etc/machine-id /var/lib/dbus/machine-id; \
    test "$(readlink /etc/machine-id)" = /home/agent/.config/yesand/machine-id

# ------------------------------------------------------------------------------
# yesand and the entrypoint (change with this repository, so last)
# ------------------------------------------------------------------------------
COPY --from=yesand-builder --chown=root:root /out/yesand /usr/local/bin/yesand
COPY --chown=root:root docker/entrypoint.sh /usr/local/bin/yesand-entrypoint.sh
# The image-layer tools must stay root:root and not group/other-writable
# (tamper resistance); fail the build if an installer left anything else.
# /usr/local/share/fonts is Ubuntu's own root:staff 2775 directory (base-files).
RUN set -eu; \
    chmod 0755 /usr/local/bin/yesand /usr/local/bin/yesand-entrypoint.sh; \
    bad="$(find /usr/local /opt /usr/libexec/docker ! -type l ! -path /usr/local/share/fonts \
      \( ! -user root -o ! -group root -o -perm -0020 -o -perm -0002 \) -print | head -n 20)"; \
    if [ -n "${bad}" ]; then printf 'not root:root or group/other-writable:\n%s\n' "${bad}" >&2; exit 1; fi

# The entrypoint starts as root only to map `agent` to PUID / PGID, then drops
# to `agent` with setpriv before anything else runs (see entrypoint.sh).
USER root
WORKDIR /home/agent

# PATH: the system and image-layer (root-owned) directories come first and the
# directories `agent` can write (Nix profiles, ~/.local/bin on the volume) last,
# so a command of the same name always resolves to the image's own, including
# for a root `docker exec` (which does not go through the entrypoint).
ENV PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/opt/hermes/bin:/opt/Orca/resources/bin:/usr/local/go/bin:/home/agent/.nix-profile/bin:/nix/var/nix/profiles/default/bin:/home/agent/.local/bin" \
    NIX_SSL_CERT_FILE="/etc/ssl/certs/ca-certificates.crt" \
    GOPATH="/home/agent/go" \
    LIBGL_ALWAYS_SOFTWARE=1 \
    ELECTRON_DISABLE_SANDBOX=1 \
    ORCA_PORT=6768 \
    ORCA_BIND=0.0.0.0

EXPOSE 6768

ENTRYPOINT ["/usr/local/bin/yesand-entrypoint.sh"]
