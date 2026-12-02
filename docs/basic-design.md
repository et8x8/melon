# 基本設計書：yesand（Orca ベース AI エージェント駆動開発フレームワーク）

本書は [要件定義書](requirements.md) に基づき、Go 製単一バイナリ CLI **`yesand`** と運用定義ディレクトリを分離する chezmoi 型アーキテクチャ、責務分担、ディレクトリ構成、定義スキーマ、実行フローの基本設計を定める。
各 YAML 定義ファイルで指定可能な全パラメータと記述例は [YAML 定義リファレンス](yaml-reference.md) を参照。

---

## 1. 全体アーキテクチャ

### 1.1 コンポーネント構成図

```mermaid
flowchart TB
    Human["人間 / 将来: Orca Bots (Slack, GitHub等)"]

    subgraph ControlDir["運用定義ディレクトリ（任意のディレクトリ / Git 管理推奨・非必須）"]
        Commander["司令塔エージェント（AGENTS.md / CLAUDE.md に従い yesand を操作）"]
        CFG["config.yaml（schema_version・Orca/nono/CLI設定）"]
        WF["workflows/（ワークフロー: 実行可能）"]
        SubWF["steps/（ステップ: 再利用部品）"]
        WK["workers/（ワーカープロファイル定義）"]
        AG["agents/（目的別エージェント定義・フォールバック候補リスト）"]
        KN["knowledge/（raw: 生の学び / curated: 整理済み知見）"]
        SNAP[".state/runs/<run_id>/definition-snapshot/（実行時定義凍結）"]
    end

    Bin["yesand（Go 製単一 CLI バイナリ / システム導入・改ざん不可）"]

    subgraph Orca["Orca 基盤 (orca.dev)"]
        Orch["Orca Orchestration（監督・worker_done・ask/reply・escalation）"]
        WT["Orca Worktree & Terminal 管理"]
    end

    subgraph IsolatedWorkers["隔離されたワーカー実行環境（対象リポジトリの worktree 群）"]
        subgraph Box1["nono サンドボックス + PATH ラッパー"]
            W1["Worker 1 (Claude / Codex 等)"]
        end
        subgraph Box2["nono サンドボックス + PATH ラッパー"]
            W2["Worker 2 (Claude / Codex 等)"]
        end
        Curator["Curator（オンデマンド起動・知見整理）"]
    end

    TargetRepo["対象プロジェクトリポジトリ（PR単位で反映）"]

    Human <--> Commander
    Commander --> Bin
    Bin --> CFG
    Bin --> WF
    Bin --> SubWF
    Bin --> WK
    Bin --> AG
    Bin --> SNAP
    Bin --> WT
    Bin <--> Orch
    Orch <--> W1
    Orch <--> W2
    WT --> Box1
    WT --> Box2
    Box1 -.-> TargetRepo
    Box2 -.-> TargetRepo
    W1 -- "戻り値 / 学び記録" --> Bin
    W1 -- "学び記録" --> KN
    Curator <--> KN
    Curator -- "改善提案" --> Commander
```

### 1.2 レイヤー別の責務分担

自前実装を最小限に抑えつつ改ざん耐性を高めるため、責務を明確に 3 層へ分離する。

| レイヤー | 担当ツール | 担う責務 |
|---|---|---|
| **基盤層（環境・通信）** | **Orca** (`orca` CLI / Orchestration / Bots) | Git worktree 作成・管理、ターミナル起動、ワーカーの監督・完了通知（`worker_done`）・質問/回答（`ask`/`reply`）・追加指示（`send`）、外部サービス連携（将来: Bots） |
| **隔離層（OS 強制）** | **`nono`** ＋ **`PATH` ラッパー (shim)** | macOS (Seatbelt) / Linux (Landlock) でのパス読み書き制限・ネットワーク遮断・秘密鍵プロキシ隠蔽（実効防御）、および `PATH` ラッパーによる誤操作防止（ソフトガード） |
| **規律・合成層（ツール本体＋定義）** | **Go 単一バイナリ `yesand`** ＋ **運用定義ディレクトリ** | `yesand init` による雛形生成、スキーマ互換検証、実行時定義スナップショット凍結、ワークフロー／ステップ状態遷移制御、上限ステップ数監視、自己改善ループ支援 |

---

## 2. コア概念モデル（3つの分離）

汎用性と再利用性を高めるため、**Project**・**Worker**・**Workflow** の責務を厳格に分離する。

```mermaid
flowchart LR
    P["Project\n（対象リポジトリ・ブランチ情報）"]
    W["Worker\n（CLI・既定モデル/effort・プロンプト・権限・安全柵・戻り値定義）"]
    WF["Workflow / Step\n（実行順・条件分岐・差し戻し/上限ステップ数・入れ子・モデル/effort上書き・終了判定）"]

    WF -- "どのワーカーをどのモデル/effortで使うか指定" --> W
    WF -- "どのリポジトリで実行するか指定" --> P
```

* **Project**: 「どこに対して作業するか」（対象リポジトリのパス、デフォルトブランチ等）
* **Worker**: 「誰が・どんな権限と安全柵の中で動き、何を返せるか」（実行順序や差し戻し条件は持たない）
* **Workflow / Step**: 「どの順番で `worker` / `command` / 再利用 `step` を実行し、結果に応じてどう遷移・差し戻し・終了するか」

> **分離のメリット**: Worker から実行手順やリトライ制御を切り離すことで、同じ `go-programmer` ワーカーを「厳密に lint まで回すワークフロー」「軽量なプロトタイプ実装ワークフロー」「完全自動マージループ」のいずれからもそのまま再利用できる。

---

## 3. リポジトリ分離とディレクトリ構成（chezmoi 型）

ツール本体（Go 言語で実装・ビルドする単一バイナリ `yesand`）と、ユーザー／チームが運用する定義ディレクトリを分離する。

### 3.1 ツール本体リポジトリ（`yesand` / 本リポジトリ）

```text
<yesand-repo>/
├── cmd/yesand/                  # Go 製単一 CLI バイナリのエントリポイント
├── internal/                    # ワークフロー実行器・Orca/nono アダプタ・式評価・HTML 生成・検証
├── templates/                   # `yesand init` で運用定義ディレクトリへ展開する標準雛形
├── docker/                      # Orca リモート実行用の Docker 構成（orca-yesand + dind サイドカー）
├── docs/
│   ├── requirements.md          # 要件定義書
│   ├── basic-design.md          # 基本設計書（本書）
│   ├── yaml-reference.md        # YAML 定義リファレンス（ユーザー向け）
│   ├── status-and-concerns.md   # 実装状況・未実装内容・懸念点まとめ
│   └── specs/                   # Gherkin 記法の仕様・テストケース群（*.feature）
├── go.mod / go.sum
└── devbox.json
```

### 3.2 運用定義ディレクトリ（ユーザー／チーム側。Git 管理推奨・非必須）

`yesand init` で雛形を生成する。`yesand` は **`--dir <path>` ＞ 環境変数 `YESAND_DIR` ＞ カレントディレクトリ** の順で対象ディレクトリを解決する。実行可能な **ワークフロー**（`workflows/`）と再利用可能な **ステップ**（`steps/`）はネストさせず並列ディレクトリで分離する。

```text
<yesand-dir>/
├── AGENTS.md / CLAUDE.md        # 司令塔への指示書（yesand 前提で対話・実行するルール）
├── config.yaml                  # schema_version・Orca/nono/CLI・プロジェクトインデックス設定
├── config.local.yaml            # マシン固有のローカル運用設定（Git 管理対象外: 自動 push 設定等）
├── prompts/                     # 再利用可能なプロンプト部品（モデル別・役割別に組み合わせ可能）
│   ├── common.md                # 全ワーカー共通の作法（戻り値出力形式・学び記録ルール等）
│   ├── go-programmer.md         # Go プログラマー共通指示
│   ├── claude-style.md          # Claude 向けの補足指示
│   └── codex-style.md           # Codex 向けの補足指示
├── agents/                      # 目的別エージェント定義（優先順の複数候補・フォールバック定義）
│   ├── coder.yaml               # 実装用（例: Claude → Codex へフォールバック）
│   ├── reviewer.yaml            # コードレビュー用
│   └── security-reviewer.yaml   # セキュリティレビュー用
├── workers/                     # ワーカー定義（agent参照または単一指定・権限・戻り値）
│   ├── go-programmer.yaml       # Go プログラマー（agent: agents/coder を参照）
│   ├── code-inspector.yaml      # 読み取り専用・検査結果（真偽値/数値等）を返すワーカー
│   └── curator.yaml             # knowledge/ のみ書き込み許可
├── workflows/                   # ワークフロー（実行可能なエントリポイント）
│   ├── feature-pr.yaml          # 実装 → 検査/レビュー → 承認 → PR作成
│   └── auto-loop.yaml           # 将来: 人間承認なしの自動改善/マージループ
├── steps/                       # ステップ（workflows/ や他の steps/ から呼び出される再利用部品）
│   ├── implement-go.yaml        # 実装(worker) → go fmt(cmd) → lint(cmd) → 差し戻しループ
│   ├── code-review.yaml         # 別モデル検査/レビュー → 判定結果返却
│   └── publish-pr.yaml          # push & PR作成
├── knowledge/
│   ├── raw/                     # ワーカーが記録する生の学び（整理後にアーカイブ）
│   └── curated/                 # キュレーターが整理・統合した共有知見
└── .state/                      # 実行中の一時状態・定義スナップショット・戻り値・プロジェクト要約インデックス（.gitignore 対象）
```

### 3.3 CLI サブコマンド体系（`yesand` / `spf13/cobra`）

サブコマンド管理・フラグ解析・ヘルプ生成には Go の **`github.com/spf13/cobra`** を採用する。`--dir <path>` はルートコマンドの PersistentFlag として全サブコマンド共通で利用可能とする。

| コマンド | 用途 |
|---|---|
| `yesand init [<dir>]` | 運用定義ディレクトリの雛形を生成（`config.yaml` 既存時は拒否し、他の既存ファイルは上書きしない） |
| `yesand catalog [--kind ...] [--tag ...] [--format text\|json\|yaml]` | `workflows/`・`steps/`・`workers/`・`agents/` の先頭 YAML ヘッダのみを一覧出力 |
| `yesand validate [--json]` | `schema_version` および全定義ファイル（呼び出しルール・循環参照・セッション契約・並列制約）を検証 |
| `yesand render <id> [--kind workflow\|step] [--input k=v ...] [--inputs-file <path>] [--expand-depth N] --out <path>` | チャット確認用の縦フロー HTML を生成 |
| `yesand run <workflow-id> [--input k=v ...] [--inputs-file <path>] [--worktree <path>] [--continue-from <run-id>]` | 定義スナップショットを先に凍結して検証・実行（`--resume <run-id>` / `--approve` / `--reject` / `--comment` / `--answer KEY=回答` / `--interactive` 対応） |
| `yesand status [<run-id>] [--all] [--json]` | 実行状態・承認待ちの確認 |
| `yesand close <run-id> [--keep-worktree] [--dry-run]` | worktree 同一性照合のうえ worktree とセッション状態を片付け |
| `yesand projects list [--json] [--stale-only] \| update <project-id> (--summary <text> \| --summary-file <path>) [--token <refresh-token>]` | Orca 管理リポジトリの自動一覧・要約インデックスの鮮度確認と世代検証付き要約更新 |
| `yesand knowledge status [--json] \| add --body-file <file>` | 生の学びの件数確認・追加 |
| `yesand internal snapshot \| import-commit` | 内部ヘルパー用の隠しサブコマンド（`command` ステップから `${run.yesand}` 経由で呼び出し） |

* **終了コード**: `0`（成功） / `1`（失敗） / `2`（使い方・定義エラー） / `3`（人間の判断待ち） / `130`（`SIGINT`・`SIGTERM` による中断）
* **`schema_version` 互換チェック**: 運用定義ディレクトリ直下の `config.yaml`（`yesand init` が既定値入りの雛形を生成。バイナリ側に暗黙既定値は持たない。ただし `nono.enabled` のみ省略時 `true` とする例外を設ける）に整数 `schema_version: 1` を持ち、`init` 以外の全コマンドで未指定・不一致時はエラーとする（`--resume` 時は凍結済みスナップショットの `config.yaml` のみを読む）。
* **承認・回答キーの解決**: `--approve` / `--reject` / `--answer` は実行キー（例：`approve#1`, `implement#1/fix#2:escalation-1`）を正式とするが、待機中が 1 件のみで指定値がそのステップ ID または `escalation` と一致する場合は省略形も受け付ける。

---

## 4. 定義ファイル共通規約（先頭 YAML ヘッダ）・エージェント定義・ワーカー定義

### 4.0 全定義ファイル共通：先頭 YAML ヘッダ（プログレッシブ・ディスクロージャー）

AI が後から既存の `workflows/`・`steps/`・`workers/`・`agents/` を探索・再利用・編集する際、全ファイル本文を読み込むとコンテキストを圧迫する。そのため、`SKILL.md` のフロントマターと同様に、**すべての定義ファイルの先頭を統一 YAML ヘッダ（マルチドキュメント YAML の第1ドキュメント `--- ... ---`）** とする。

```yaml
---
id: implement-go
kind: step                     # workflow | step | worker | agent
name: Go 実装・品質検証ステップ
description: Go の実装後に fmt・lint・test を機械検証し、NG なら自動差し戻しして commit する
tags: [go, implement, lint, test]
inputs: [worktree, task_spec]
outputs: [commit_sha]
---
# 第2ドキュメント以降に本体定義（steps: / sandbox: 等）を記述
```

* **AI の探索フロー**: 司令塔や編集担当 AI は、まず `yesand catalog`（または各ファイル先頭のヘッダブロックのみ）を読み込んで全体マップを把握し、再利用・編集対象と確定したファイルだけ本体を読み込む。

### 4.1 目的別エージェント定義の基本設計（`agents/`）

「実装用（`coder`）」「レビュー用（`reviewer`）」「セキュリティレビュー用（`security-reviewer`）」のように、**用途・目的ごと** に実行候補となるエージェントの優先リストを `agents/<agent-id>.yaml` に集約して定義する。これにより、個々の `workers/` や `workflows/` に複数エージェントを繰り返し書く乱雑さを防ぐ。

#### 定義イメージ（例：`agents/coder.yaml` / `agents/security-reviewer.yaml`）

```yaml
---
id: coder
kind: agent
name: 実装用エージェント
description: 日常的なコード実装・修正向けのエージェント候補リスト（レートリミット・障害時は次候補へフォールバック）
tags: [coding, implement]
---
candidates:                    # 定義順に実行可能な候補から試行（1件以上必須）
  - cli: claude                # 第1候補：Claude Sonnet
    model: "claude-sonnet-4-6"
    effort: "medium"
    network_allow_domains:     # 任意：この候補の API 通信に必要なドメイン（worker 側と自動マージ）
      - "api.anthropic.com"
    prompts:                   # 任意：この候補固有の補足プロンプト（worker の prompts 末尾に連結）
      - prompts/claude-style.md
  - cli: codex                 # 第2候補：Claude がレートリミット・障害時に自動フォールバック
    model: "gpt-5.4"
    effort: "high"
    network_allow_domains:
      - "api.openai.com"
    prompts:
      - prompts/codex-style.md
```

```yaml
---
id: security-reviewer
kind: agent
name: セキュリティレビュー用エージェント
description: セキュリティ観点のコードレビュー・脆弱性検査向けのエージェント候補リスト
tags: [security, review]
---
candidates:
  - cli: codex
    model: "gpt-5.4"
    effort: "high"
    network_allow_domains: ["api.openai.com"]
    prompts: [prompts/codex-style.md]
  - cli: claude
    model: "claude-opus-4-6"
    effort: "high"
    network_allow_domains: ["api.anthropic.com"]
    prompts: [prompts/claude-style.md]
```

#### フォールバック実行ルール
* `candidates` の先頭から順に起動・実行を試行し、最初に利用可能な候補でタスクを遂行する。
* **フォールバック対象（次候補へ切り替え）**: レートリミット（429 / usage limit / quota exhausted）、API 障害・5xx・ネットワークタイムアウト、CLI 未導入・認証切れ・起動失敗（`agent_readiness` タイムアウト等）といった **AI サービス・実行環境起因の実行不可**。
* **フォールバック対象外（切り替えず通常失敗）**: ワーカーが正常動作したうえでのタスク失敗報告、`allowed_diff_paths` 違反、`outputs` スキーマ違反、サンドボックスによる正当な操作拒否など（これらはワークフロー側の `on_failure` や差し戻し遷移で扱う）。
* 全候補が利用不可だった場合は試行履歴と最後のエラー理由を記録し、当該 `worker` ステップを失敗（`failure`）とする。
* 選択された候補に `network_allow_domains` や `prompts` がある場合は、ワーカー側の `sandbox.network_allow_domains`（和集合マージ）および `prompts`（末尾へ連結）に自動統合される。

### 4.2 ワーカー定義の基本設計（`workers/`）

ワーカーは `workers/<worker-id>.yaml` で定義する。実行順序・検証コマンド・差し戻し回数は持たず、**実行主体・プロンプト構成・権限・戻り値スキーマ** に専念する。

* **エージェント指定 (`agent`)**: 以下の 2 形式のいずれか一方を指定する（ワーカー側に複数候補リストは書かない）。
  * **目的別エージェント参照（文字列）**: `agent: agents/coder` のように `agents/` 配下の定義を参照する（フォールバック候補リスト込みで適用）。
  * **単一直接指定（インラインオブジェクト）**: `{ cli, model, effort }` を直接記述する。
* **プロンプトの配列合成 (`prompts`)**: `prompts` には複数のプロンプトファイルパス（`prompts/*.md` 等）またはインライン文字列を配列で指定でき、`yesand` が配列の順に文字列連結（改行区切り）して最終プロンプトを組み立てる。

#### 定義イメージ 1（`agents/` 参照を使う例：`workers/go-programmer.yaml`）

```yaml
---
id: go-programmer
kind: worker
name: Go プログラマー
description: Go の実装・修正を担当するワーカー
tags: [go, implement]
---
agent: agents/coder            # agents/coder.yaml の候補リストを優先順に試行

prompts:                       # 指定順に文字列連結（選択された候補の prompts も末尾に連結）
  - prompts/common.md
  - prompts/go-programmer.md

sandbox:                       # nono に渡す隔離ルール（macOS / Linux 共通記述）
  read_allow:
    - "${WORKTREE}"
    - "${GOPATH}/pkg/mod"
  write_allow:
    - "${WORKTREE}"
    - "${GOCACHE}"
  network_allow_domains:       # 選択された候補の network_allow_domains と自動マージされる
    - "proxy.golang.org"
  secrets_proxy: true          # nono ファントムトークンによる秘密鍵隠蔽を有効化

command_policy:                # PATH ラッパー（shim）で CLI 非依存に遮断
  deny_commands:
    - "git push"
    - "git reset --hard"
    - "git rebase"
    - "rm -rf"

allowed_diff_paths:            # 変更を許可するパス（glob）。範囲外の変更は完了時に機械検出
  - "**/*.go"
  - "go.mod"
  - "go.sum"

outputs: {}                    # 戻り値不要の場合は空または省略可
```

#### 定義イメージ 2（単一インライン指定＋構造化戻り値例：`workers/code-inspector.yaml`）

単一エージェントをインラインで直接指定する形式も利用できる。自然言語による検査結果や数値カウントなどを構造化データとして返却し、ワークフローの遷移条件に使える。

```yaml
---
id: code-inspector
kind: worker
name: コード検査ワーカー (Codex)
description: 指定観点でコードを検査し、構造化された判定結果を返す読み取り専用ワーカー
tags: [review, inspect, codex]
outputs: [no_duplicate_logic, matching_function_count, summary]
---
agent:                         # 単一直接指定（`agent: agents/reviewer` の参照形式も可）
  cli: codex
  model: "gpt-5.4"
  effort: "high"               # 任意：推論強度（workflow / step 側で上書き可能）

prompts:
  - prompts/common.md
  - prompts/code-inspector.md
  - prompts/codex-style.md

sandbox:
  read_allow: ["${WORKTREE}"]
  write_allow: []              # 読み取り専用（変更不可）
  network_allow_domains: ["api.openai.com"]
  secrets_proxy: true

command_policy:
  deny_commands: ["git push", "rm"]

outputs:                       # 任意：構造化戻り値のスキーマ定義
  no_duplicate_logic:
    type: boolean
    description: "重複処理が存在しないこと"
  matching_function_count:
    type: number
    description: "指定条件に一致する関数の数"
  summary:
    type: string
    description: "検査結果の要約と指摘箇所"
```

* **戻り値の受け渡し方式**: ワーカーは完了時に所定のパス（例：`.state/runs/<run_id>/steps/<step_id>/output.json`、ここだけ書き込み許可）へ JSON を書き出し、`yesand` がスキーマ検証したうえで後続ステップの条件式（`steps.<id>.outputs.<field>`）へ提供する。

---

## 5. ワークフローおよびステップ定義の基本設計

### 5.1 呼び出しルールと入力パラメータ・上限ステップ数

| ディレクトリ | 名称 | 役割 | 直接実行 | 他からの呼び出し (`uses`) | 入力パラメータ (`inputs`) | 上限ステップ数 (`max_steps`) |
|---|---|---|---|---|---|---|
| **`workflows/`** | **ワークフロー** | 実行可能なエントリポイント | 可 | **不可**（再呼び出し禁止） | **定義可**（対話時にユーザーが指定） | **定義可**（超過時はワークフロー強制失敗） |
| **`steps/`** | **ステップ** | 再利用可能な部品 | 不可 | **可**（`workflows/` および他の `steps/` から呼び出し可。循環参照は禁止） | **定義可**（呼び出し元から `with` で渡す） | **定義可**（ファイル内上限を超過時は当該ステップ強制失敗） |

* **無限ループ防止 (`max_steps`)**: 差し戻しループ等で永遠にトークンを消費する事故を防ぐため、`workflows/`・`steps/` の各 YAML ファイルごとに **最大実行ステップ数 (`max_steps`)** を定義できる（未指定時はランタイム既定の上限値を適用）。上限を超えた時点で強制的に **失敗（`failure`）** として終了する。

### 5.2 モデルおよび `effort` 指定の優先順位と非対応対策

`model` および `effort` は `workflows/*.yaml` の `sessions.<name>`・`workflow` 本体・`agent` 定義の 3 階層で指定可能とし、以下の優先順位で解決する（上位が未指定の場合に下位へフォールバック）。セッション内でモデル設定を一元化することで、同一セッションに対するモデル・`effort` の矛盾を防ぐ。

```text
sessions.<name>.(model|effort)  >  workflow.(model|effort)  >  選択された agent.(model|effort)  >  CLI の既定値
```

* **`agents/`（複数候補フォールバック）時の上書きルール**: `sessions.<name>` や `workflow` で `model` / `effort` が上書き指定されている場合、**第 1 候補（先頭候補）にのみ適用し、2 番目以降のフォールバック候補へ切り替わった際は同一 CLI であっても候補自身の `model` / `effort` を使用する**（Opus → Sonnet のような同一 CLI 内フォールバックを成立させ、別プロバイダ間のモデル名不整合も防ぐ）。
* **CLI 起動引数の変換**: `orca orchestration worker-start --terminal` は `--model` / `--effort` と併用できないため、`yesand` 内の **CLI アダプタ層** が各 CLI 固有の起動引数（例：Claude Code の `--effort`、Codex の `model_reasoning_effort` 等）へ変換して `nono run` 内で渡す。
* **非対応 CLI・モデル時の振る舞い**: `(cli, model, effort)` の組み合わせを解決後に検証し、対象 CLI やモデルが `effort` に非対応の場合は **警告ログを出力して `effort` を無視（フォールバック）** する。上位で `model` だけ上書きした際に下位の `effort` が非対応モデルへ渡ってクラッシュするのを防ぐ。

### 5.3 ステップ種別と状態遷移

| ステップ種別 | 説明 |
|---|---|
| `worker` | 指定ワーカーを起動・実行し、成功/失敗と任意の `outputs` を得る |
| `command` | LLM を介さずシェルコマンドを決定論的に実行し、終了コードと標準出力/エラーを得る |
| `step` | 再利用ステップ（`steps/` 配下の定義）を呼び出し、その成否（`success` / `failure`）と `outputs` を得る |
| `group`（入れ子ステップ） | 複数の子 `steps` を内包して実行（`sequential` / `parallel`）し、集約結果で分岐する |
| `session` | 名前付きセッションの会話履歴を `clear`（初期化）または `compact`（要約圧縮）する |
| `human_approval` | 人間の承認を待つゲート（自動ループでは使用しない） |

#### 遷移アクション（各ステップ・入れ子グループ共通）
実行結果や条件式に応じて、次のいずれかを指定する：
* `next: <step_id>` — **同一階層の `steps` 配列内にある** 指定ステップまたは `group` へ遷移（前段ステップへの差し戻しを含む。異なる階層への飛び越し遷移は禁止）
* `finish: success` — このワークフロー／ステップ（順次 `group` 内ではその `group`）を **成功完了**
* `finish: failure` — このワークフロー／ステップ（順次 `group` 内ではその `group`）を **失敗終了**

#### セッション宣言 (`sessions`) と差し戻し上限 (`max_retries`) のルール
複数の `steps/` ファイルを跨いで同じ AI セッションを矛盾なく共有するため、**「`workflows/` がセッションの実体を提供し、`steps/` は必要なセッション名を要求する」** 契約ベースの設計とする。

* **提供側（`workflows/*.yaml` の `sessions:` マップ）**:
  * そのワークフローで使用するすべてのセッションを `sessions:` に定義し、各セッションに **`worker`（必須）・`model`（任意）・`effort`（任意）・`max_retries`（任意）** を 1 箇所で紐づける。
  * これにより、同一セッション名に対して異なる `worker`・`model`・`effort` が混ざる矛盾を構文レベルで防ぐ。
* **要求側（`steps/*.yaml` の `sessions:` 配列）**:
  * その再利用ステップが必要とするセッション名の一覧（例：`[implementer, reviewer]`）だけを宣言する。`steps/*.yaml` は特定の `worker` に一切依存しない。
  * 呼び出し元の `workflows/` が要求されたすべてのセッションを提供していることを起動前バリデーションで検証する。
  * 既定では同名セッションが自動で紐づくが、同じ再利用ステップを別セッションへ割り当てたい場合は、呼び出し側の `type: step` で `sessions: { implementer: backend-implementer }` のように名前付き引数として差し替えられる。
* **`type: worker` ステップの呼び出しと差し戻し上限 (`max_retries`)**:
  * `type: worker` ステップでは **常に `session: <session_name>` のみを指定** し、`worker`・`model`・`effort`・`max_retries` は直接記述しない（すべて `workflows/` の `sessions:` 宣言側の設定に従う）。
  * Run 内でその `session` が初めて実行されるとセッションが作成され、2 回目以降の実行では同一セッションを再利用して既定（`count_as_retry: true`）で差し戻しカウンタを加算する（`sessions.<name>.max_retries` を超過した場合は強制的に失敗終了）。
  * 差し戻しではなく追加指示として再利用したい場合は **`count_as_retry: false`** を指定でき、差し戻し回数にカウントされない（ただしファイル全体の `max_steps` には常にカウントされる）。
  * 再利用ステップ呼び出し（`type: step`）の再実行上限については、`type: step` 側に `max_retries` を指定する。
  * セッションが `agents/` 定義の複数候補で動いていた場合、既定では実際に成功した候補のセッションを再利用する。再利用時にレートリミット等で続行不能になった場合は、同一 worktree を維持したまま `candidates` の次候補へフォールバックする（履歴消失対策は §6.4 参照）。

#### セッション制御 (`type: session`: `clear` / `compact`) のルール
長時間の修正ループによるコンテキスト肥大化を防ぐため、`type: session` ステップで名前付きセッションを制御できる。

* **`action: clear`**: 対象セッションの CLI セッション ID と要約メモ（`handover.md`）を破棄し、次回実行時に真っさらな新品セッションで起動する。
* **`action: compact`（CLI 非依存のハンドオーバー要約方式）**:
  1. 現在のセッションへ「ここまでの目的・設計判断・変更点・残課題」を専用ファイル（`.state/.../sessions/<session>/handover.md`）へ書き出させる。
  2. CLI セッション ID をリセットし、次回起動時は新品セッションの先頭へ `handover.md` を自動注入して文脈を引き継ぐ。
* **発動条件（`when` 式）**: `sessions.<session_name>.*` として以下のメトリクスを参照できる：
  * `context_usage_percent`: コンテキスト使用率（%。CLI アダプタによる隔離ログからの近似値であり厳密保証はしない。取得できない場合は `null`）
  * `idle_minutes`: そのセッションを前回実行してからの経過時間（分）
  * `turns`: そのセッションでの累積実行回数
  * `exists`: そのセッションが既に存在するか（真偽値）

#### 入れ子ステップ（`group`）の集約分岐条件と階層ルール
子 `steps` の実行結果を集約し、以下の 3 状態に対して遷移先を指定できる：
* `on_all_succeeded`: 子ステップが **すべて成功** した場合
* `on_some_succeeded`: 子ステップが **一部成功**（1つ以上成功かつ1つ以上失敗）した場合
* `on_all_failed`: 子ステップが **すべて失敗** した場合

* **入れ子時の遷移スコープと集約ルール**:
  * 遷移先 `next` に指定できるのは、**同じ親の `steps` 配列（同一階層）にあるステップまたは `group` の `id` のみ** とする（親階層・別 `group` 内への飛び越し遷移は起動前検証エラー）。
  * **`execution: sequential` の `group` 内**:
    * 子ステップおよび入れ子の子 `group` は、同階層 ID への遷移（`on_success` / `on_failure` / `transitions` / `on_all_succeeded` 等）および当該親 `group` の終了（`finish: success` / `failure`）を指定できる。
    * 遷移を省略した子の既定動作は、成功・失敗にかかわらず次の子へ進み、末尾の子まで到達したら集約する。
    * 集約結果の決定: 末尾まで到達して終わった場合は一度でも実行した子それぞれの最後の結果で集約（未実行の子は数えない）、子の `finish: success` で終わった場合は `all_succeeded`、子の `finish: failure` で終わった場合は `all_failed` とする。
    * 子ステップの実行もファイル単位の `max_steps` に計上され、順次 `group` 内の差し戻しループも `max_steps` で停止する。
    * **再開時の経路固定**: 各ステップで選んだ遷移（`chosen`）および完了済み `group` で実際に実行した子の順序（`path`）を状態に記録し、中断からの再開時は遷移・`when`・集約を評価し直さず記録済みの経路を復元する（中断中にセッションのメトリクス等が変化しても中断前の経路をたどる）。
    * **確認用 HTML（`yesand render`）の遷移表示**: エンジンの評価順（`group` の集約 → `transitions` → `on_success` / `on_failure` → 既定）で表示し、未指定側の既定遷移も「（既定）」付きで必ず出力する（`transitions` に `default` がない場合は「上記以外で成功／失敗」、順次 `group` の子は「次の子ステップへ（失敗しても続行）」／末尾は「group の集約へ」・`finish` は「group を成功終了／失敗終了」、子 `group` の未指定集約分岐は「失敗として下の遷移に従う」、`when` 付きステップの成功経路には「スキップ時」を併記、並列 `group` の子には遷移表を出さない）。
  * **`execution: parallel` の `group` 内**: 子ステップ・子 `group` は並列に独立実行されるため個別の遷移先（`on_success` / `on_failure` / `transitions` / `on_all_succeeded` 等）は持てず、実行結果を親 `group` の集約へ返すのみとする。

### 5.4 定義イメージ

#### 再利用ステップ例：`steps/implement-go.yaml`
`worker` 実行と `command` 実行を組み合わせ、失敗時の差し戻し条件・回数上限およびファイル内上限ステップ数を定義する例。

```yaml
id: implement-go
description: Go 実装 → fmt → lint → テストを通過するまで差し戻してローカル commit する
max_steps: 20                  # このステップファイル内での最大実行ステップ数（超過時は強制 failure）

sessions:                      # この再利用ステップが呼び出し元に要求するセッション名（worker には依存しない）
  - implementer

inputs:
  worktree: { required: true }
  task_spec: { required: true }

steps:
  - id: implement
    type: worker
    session: implementer       # workflows/ 側で定義された implementer セッションを実行
    prompt: "${inputs.task_spec}"
    on_success: { next: format }
    on_failure: { finish: failure }

  - id: format
    type: command
    cmd: "go fmt ./..."
    on_success: { next: quality_checks }
    on_failure: { finish: failure }

  # 入れ子ステップの例（lint と test をまとめて実行し、集約結果で分岐）
  - id: quality_checks
    type: group
    execution: parallel        # sequential | parallel
    steps:
      - id: lint
        type: command
        cmd: "golangci-lint run ./..."
      - id: test
        type: command
        cmd: "go test ./..."
    on_all_succeeded: { next: commit }
    on_some_succeeded: { next: maybe_compact } # 失敗時は必要に応じて圧縮してから修正へ差し戻し
    on_all_failed: { next: maybe_compact }

  # 必要に応じて会話履歴を圧縮してから差し戻す
  - id: maybe_compact
    type: session
    session: implementer
    action: compact
    when: "sessions.implementer.context_usage_percent >= 70 || sessions.implementer.idle_minutes >= 60"
    on_success: { next: fix }

  - id: fix
    type: worker
    session: implementer       # 同一セッションを再利用し差し戻し回数にカウント
    # count_as_retry: false    # 追加指示として再利用し、差し戻し回数に含めない場合は false を指定
    prompt: "以下の検証エラーを修正してください:\n${steps.quality_checks.errors}"
    on_success: { next: format }
    on_failure: { finish: failure }

  - id: commit
    type: command
    cmd: "git add -A && git commit -m '${inputs.commit_message}'"
    on_success: { finish: success }
    on_failure: { finish: failure }
```

#### 実行可能ワークフロー例：`workflows/feature-pr.yaml`
ワークフロー冒頭の `sessions:` で使用するワーカーと差し戻し上限を一括定義し、再利用ステップの成否や検査ワーカーの戻り値を使って条件分岐する例。

```yaml
id: feature-pr
description: 実装・品質検査・PR 作成までを行う標準ワークフロー
model: "claude-sonnet-4-6"     # ワークフロー共通モデル（sessions 側未指定時に適用）
effort: "medium"               # ワークフロー共通 effort（sessions 側未指定時に適用）
max_steps: 30                  # ワークフロー全体での最大実行ステップ数（超過時は強制 failure）

sessions:                      # このワークフローで使用する全セッションの実体定義
  implementer:
    worker: go-programmer
    max_retries: 3
  inspector:
    worker: code-inspector
    model: "gpt-5.4"           # セッション単位でのモデル指定が最優先
    effort: "high"

inputs:
  project: { required: true }
  task_spec: { required: true }
  require_human_approval: { default: true }

steps:
  - id: implement
    type: step
    uses: steps/implement-go   # implement-go が要求する implementer セッションを自動で紐づけ
    max_retries: 2             # このステップへの差し戻し（再実行）上限回数
    with:
      task_spec: "${inputs.task_spec}"
    on_success: { next: inspect }
    on_failure: { finish: failure }

  - id: inspect
    type: worker
    session: inspector
    prompt: "重複処理が無いこと、および公開関数の数を確認せよ"
    transitions:
      - when: "outputs.no_duplicate_logic == true && outputs.matching_function_count <= 10"
        next: approve
      - when: "outputs.no_duplicate_logic == false"
        next: implement        # 重複があれば実装ステップへ差し戻し（上限は implement 側の max_retries で制御）
      - default:
        finish: failure

  - id: approve
    type: human_approval
    when: "${inputs.require_human_approval}"
    message: "実装・検査を通過しました。PR を作成しますか？"
    on_success: { next: publish }
    on_failure: { finish: failure }

  - id: publish
    type: step
    uses: steps/publish-pr
    with:
      worktree: "${steps.implement.outputs.worktree}"
    on_success: { finish: success }
    on_failure: { finish: failure }
```

---

## 6. 対話・実行・隔離のフロー

### 6.1 対話によるワークフロー提案・試行錯誤・採用、実行確定時 Git 更新、およびプロジェクト要約インデックス

```mermaid
sequenceDiagram
    participant U as ユーザー
    participant C as 司令塔エージェント
    participant R as 運用定義ディレクトリ
    participant Y as yesand CLI
    participant O as Orca (repo list)

    U->>C: やりたいこと・目的を伝える
    C->>Y: yesand projects list（Orca 管理リポジトリ＋ローカル要約インデックス確認）
    Y->>O: orca repo list --json
    Note over C: stale なプロジェクトがあればサブエージェント等へ<br/>裏で要約更新を丸投げ（fire-and-forget・対話は止めない）
    C->>Y: yesand catalog で全定義の先頭 YAML ヘッダのみ読み込み
    Note over C: 既存ワークフローをそのまま使うか、<br/>既存をベースに別名で加工（または新規作成）するか案を組み立て
    C->>Y: yesand render で確認用の縦フロー HTML を生成
    C->>U: 「そのまま実行」または「ベース＋加工点の説明」と縦フロー HTML・inputs を提示
    U->>C: パラメータ指定・承認（または修正指示）
    Note over C: 運用定義ディレクトリが Git 管理なら、今回確定した<br/>ワークフローと依存ファイルだけ明示コミット（config.local.yaml に従い必要時 push）
    C->>Y: yesand run で承認済みワークフローを実行
    Y-->>C: 完了結果（PR URL・戻り値・外部プロジェクト更新に伴う needs_refresh 通知）
    Note over C: 外部プロジェクトが更新されたら、裏で要約更新を丸投げ
    C->>U: 結果を報告（試行ワークフローが気に入れば採用・不要分を整理）
```

* **ワークフローの 2 択提案と試行錯誤・採用**:
  1. **既存のワークフローをそのまま使う**: 「既存の `<id>` ワークフローで実行しますか？」と提案する。
  2. **既存のワークフローをベースに加工する（適切なベースが無ければ新規作成）**: 既存ワークフローは上書きせず別名でコピー・加工し、「既存の `<id>` をベースに、以下のように加工して実行するのはいかがですか？」とベース名と変更点（差分）をチャット上で説明したうえで、`yesand render` の縦フロー HTML と入力パラメータを提示する。
  * 試行錯誤で気に入ったワークフローを `workflows/` に採用（残す・改名）して繰り返し利用し、不要な試行ワークフローは整理・削除する。
* **実行確定時の限定 Git コミットと `config.local.yaml`**:
  * 運用定義ディレクトリ自身が Git リポジトリのルート（`git rev-parse --show-toplevel` が実パスと一致）である場合のみ実施する（親リポジトリ配下にある場合や非 Git ディレクトリではスキップ）。
  * ユーザー承認により実行するワークフローが確定した直後（`yesand run` 実行前）に、司令塔が **今回実行が確定したワークフローおよびその依存定義ファイル（参照する `steps/`・`workers/`・`agents/`・`prompts/` 等）のうち未コミット差分があるものだけ** を明示指定してコミットする（`git add -A` は禁止し、同じ会話内で作成した他の未確定ワークフローを巻き込まない）。コミット前に各ファイルの差分が承認済みの変更だけであることを確認し（承認外の変更を含むファイルは扱わない）、パスは `GIT_LITERAL_PATHSPECS=1` でリテラルとして渡す。
  * `git push` の要否は Git 管理対象外のローカル設定ファイル `config.local.yaml`（`.gitignore` 対象）で管理する（既定: `git.auto_commit: true`, `git.auto_push: false`, `git.confirmed: false`）。`config.local.yaml` が通常ファイル（シンボリックリンクでない）かつ Git 未追跡（`git ls-files --error-unmatch` が終了コード 1 で該当なし。Git 自体の失敗など判定できない場合は自動 push 無効）のときのみユーザー保存設定として扱う。
  * 初回対話時にのみ司令塔がユーザーへ「既定のコミットのみ（push しない）でよいか、自動で push するか」を確認して `config.local.yaml` に記録（`confirmed: true`）し、2 回目以降は記録済み設定に従う。自動 push を選んだ場合は `git.push_remote`・`git.push_branch`・実際の送信先 URL 一覧（`git.push_urls`：`git remote get-url --push --all <remote>` の全件）も承認を得て保存する。対象を絞った直後（差分確認の前）に親 SHA を控えておき（まだコミットのないリポジトリでは親なしとし、空のツリー `git hash-object -t tree /dev/null` を差分の基準とする）、コミット前の差分確認（`git diff <基準> -- <ファイル>`）とコミット直後の照合（`git rev-parse <SHA>^` が控えた親 SHA と一致し、初回コミットは親がないこと、かつ `git diff <基準> <SHA>` が承認済みの差分と一致すること）に同じ基準を使う（不一致なら今回のコミットとして扱わず push しない）。push 直前には、送信先 URL が承認済み `git.push_urls` と一致することに加え、送信先 URL が 1 件のみで取得元 URL（`git remote get-url <remote>`）と同一であることを検証し（条件を満たさなければ自動 push を見送りユーザーへ確認）、`<SHA>` を固定して未送信確認（`git rev-list <remote>/<branch>..<SHA>`）および送信（`git push --no-follow-tags <remote> <SHA>:refs/heads/<branch>`）を行う（`HEAD` は使わない）。
* **Orca 連携プロジェクト自動取得とローカル要約インデックス（`.state/projects-index/`）**:
  * 対象プロジェクトは手動登録ファイルを持たず、`yesand projects list` および `yesand run` の `workspace.project` は `orca repo list --json`（`kind == "git"`）から動的に取得・解決する（予約 ID `control` は運用定義ディレクトリ自身。運用定義ディレクトリ自身が Orca に登録されていても一覧には出さず、指定された場合は `control` を使うよう案内する）。
  * `workspace.project` や `yesand projects update` では、`control` のほか **Orca の `id`（UUID）→ `gitRemoteIdentity.canonicalKey` → `displayName`** の順で最初に一致した種類により解決し、その種類で 1 件に決まらない場合（`canonicalKey` や `displayName` の重複）は候補一覧を示してエラーとする。`workspace.base_branch` 未指定時は対象リポジトリの `origin/HEAD`（取得不可時は現在ブランチまたは `main`）を、フック・`fsmonitor`・`maintenance.auto`・`gc.auto` 無効化のもとで取得する。
  * プロジェクトごとの要約と鮮度メタデータ（`repo_id`・`display_name`・`canonical_key`・`path`・`summary`・`updated_at`・`indexed_head`・`needs_refresh`・`refresh_seq`）は、Git 管理外のローカルキャッシュ `.state/projects-index/` へ保存する。
  * `yesand projects list --json` は各要素に `repo_id`, `display_name`, `canonical_key`, `path`, `summary`, `updated_at`, `indexed_head`, `current_head`, `needs_refresh`, `stale`, `stale_reason`, `refresh_token`（形式: `<refresh_seq>:<HEAD の SHA>`）を返す（空なら `[]`）。端末テキスト出力では表示名・パス・要約・ID・候補一覧の制御文字を `\xNN` / `\uNNNN` へエスケープして表示し、JSON 出力は元の値のまま返す。
  * `stale` 判定は `config.yaml` の `projects.index_ttl_hours`（例: `24`）に基づき、次の優先順で `stale_reason` を決める：`missing`（エントリ未作成または要約が空）または `unreadable`（エントリ破損・読取不可）→ `needs_refresh` → `ttl_expired`（`now - updated_at > TTL`、ちょうど TTL は期限内）→ `head_changed`（`current_head` と `indexed_head` の双方が取得できた場合のみ比較）。
  * 非同期更新の競合（丸投げした古い要約が新しい `needs_refresh` や新しい世代の要約を上書きする事故）を防ぐため、`refresh_seq` は `needs_refresh` 印付け時だけでなく要約の保存時にも 1 進める（同じ `refresh_token` から始めた並行更新は先に保存したものだけが通る）。更新エージェントは最初に `yesand projects list --json` で `refresh_token` を控え、`yesand projects update <project-id> ... --token <refresh_token>` で渡す。保存時は世代（`refresh_seq`）不一致に加え、対象リポジトリの現在の HEAD とトークンの HEAD の双方が取得できていて異なる場合も、何も変えずに保存を拒否する（終了コード 1、拒否理由を標準エラーへ出力）。一致すればトークンの HEAD を `indexed_head` として保存する（`--token` 省略時はその時点の版と HEAD で保存）。要約は 64KiB 以下かつ空白のみ不可、`control` は更新対象外とする。
  * `yesand run` が外部プロジェクトを対象に成功完了すると（`--worktree` 指定時は Git の共通ディレクトリで対象プロジェクトのリポジトリであることを確認できた場合のみ）、対象プロジェクトのインデックスに `needs_refresh: true`（および `refresh_seq` 加算）を記録し、標準出力 JSON へ `project_index: {repo_id, display_name, needs_refresh: true}` を追加して標準エラーで更新を案内する（印付けに失敗しても実行結果は変えない）。司令塔は対話時・ワークフロー完了後・その他任意に判断したタイミングで、要約更新エージェント（サブエージェント等）を起動して `yesand projects update` を実行させるが、**結果は待たず・気にせず丸投げ（fire-and-forget）** とする。自前の常駐・定期実行デーモンは持たず、定期実行が必要なら Orca Automations へ委譲する。

### 6.2 隔離ワーカー起動と定義スナップショット凍結・状態遷移（Orca ソケット通信）

* **実行開始時の定義スナップショット凍結**: `yesand run` 開始時に、依存する定義一式（`workflow`・参照する全 `steps`・`workers`・`agents`・`prompts`・`config.yaml`）を `.state/runs/<run_id>/definition-snapshot/` へコピー凍結し、当該実行（`--resume` による再開を含む）は常にスナップショットのみを参照する。これにより、実行中・承認待ちの間に定義ディレクトリを自由に編集・試作しても進行中の Run や `agents/` 候補番号が壊れず、複数パターンを試行した後に良い結果の `<run_id>` の定義を採用できる。
* **Orca 公式経路の優先**: Orca の仕様変更で壊れにくい公式経路を優先し、ワーカーからの **完了報告（`worker_done`）・質問（`ask` / `reply`）・権限追加要求（`escalation`）およびワーカーへのタスク投入・催促（`worker-start` / `send`）はすべて Orca 標準の `orca orchestration`（ローカルソケット通信）** で行う。

* **同一セッションの 2 回目以降の実行方式**: 完了済みターミナルへの `orchestration send` は隔離起動環境では Orca に拒否されるため、同一名前付きセッションの 2 回目以降のステップも、新しいターミナルで CLI の会話再開（`--resume <会話 ID>` / `codex resume <ID>`）を起動し **`orca orchestration worker-start --terminal`** でタスクを渡す（完了ごとにターミナルを閉じる）。ワークフロー内のセッション再利用と `--continue-from` の継続実行は、どちらもこのコールド再開機構で行う。

> **既知のトレードオフ（許容事項）**: `nono` サンドボックス内から Orca の制御ソケットおよび設定ファイル（`orca-runtime.json`）へのアクセスを許可するため、理論上ワーカーが Orca 経由でサンドボックス外のターミナルを作成できる懸念が残る。本設計では Orca との長期的な互換性・保守性を優先し、この懸念を既知の制約として許容する（将来 Orca 側で報告専用の制限付き経路が提供された場合はそちらへ移行する）。

```mermaid
sequenceDiagram
    participant RT as yesand run
    participant O as Orca CLI / Orchestration
    participant N as nono + PATH shim
    participant W as ワーカー (Claude / Codex)

    RT->>O: orca worktree create（1実行1worktreeの隔離作成）
    loop candidates を定義順に試行（単一インライン指定は 1 回のみ）
        RT->>RT: worker + 候補agent + model/effort解決から<br/>nono設定（Orcaソケット許可含む）・PATH shim・CLI引数・合成プロンプトを生成
        RT->>O: orca terminal create --command "nono run ... -- <cli>"
        RT->>O: orca orchestration worker-start --terminal <handle>
        O->>W: タスク投入（追加指示・回答も orchestration send / reply を使用）
        alt レートリミット・API障害・起動不可
            O-->>RT: 実行不可エラー（同一 worktree を維持して次候補へフォールバック）
        else 実行完了
            W->>N: ファイル読み書き / 外部通信 / コマンド実行
            Note over N: 許可外パス・通信はカーネル/認証非渡しで実効防御<br/>禁止サブコマンドは PATH shim で誤操作防止（ソフトガード）
            W-->>O: orca orchestration send --type worker_done（必要に応じ output.json 書き出し）
            O-->>RT: 完了通知・ウェイクアップ
        end
    end
    RT->>RT: allowed_diff_paths 検査 & output.json スキーマ検証（リンク非追従）
    RT->>RT: ワークフロー定義に従い次ステップ（command / 再利用step / 差し戻し / 終了）へ遷移（max_steps監視）
```

* **並列書き込み・中断再開・セキュリティ境界の制約**:
  * 1 回の実行につき worktree は 1 つとし、1 ワークフロー内の並列 `group` に書き込みワーカー（`nono_extends` 指定を含む）を 2 つ以上同居させない（起動前検証だけでなく実行時にも排他制御する。書き込みワーカー同士の並列は別の実行として起動する）。また、サンドボックス外の `command` はワーカーおよびサンドボックス内 `command` が動いていない間だけ実行し、コマンド終了後もプロセスグループの残存を停止する（確認不能時は `StopUnconfirmed` で中止）。
  * ワーカー・サンドボックス付き `command` の `.state/` 内書き込み許可は、当該実行の状態ディレクトリ配下で管理用ファイル群（`state.json`・`events.jsonl`・`definition-snapshot`・`steps`・`sessions`・`orca-receipts`・`answers` および `.` 始まり）を除いた領域のみとし、`control` プロジェクトで worktree 全体へ書き込むワーカーは起動しない。
  * 中断（`SIGINT`・`SIGTERM`）時は新規コマンド起動を締め切ってから実行中コマンド・ワーカーを停止し、`interrupted` を保存して終了コード `130` で終了する。再開時は中断前のワーカーへ再接続せず、残存ワーカー・起動途中ターミナルをすべて停止してから CLI 会話再開で起動し直し、中断事実と受付済み回答をプロンプトで引き継ぐ（`--answer` と質問取り下げは `answers.lock` の `flock` で排他）。
  * サンドボックス外の Git 実行ではフック・`fsmonitor` に加えて `maintenance.auto`・`gc.auto` を無効化する。`orca worktree create` の応答は `result.worktree.path` のみを使用し、識別子を取得できなければ実行を中止する。
  * ワーカーが作成したコミットの取り込み（`import-commit`）では検証済みツリーとのバイト列完全一致を照合するため、Git フィルター（Git LFS 等）および改行コード正規化（`autocrlf` / `text=auto` 等）により内容が変換される対象ファイルは当面非対応とする。

### 6.3 動的権限不足時の復旧フロー
OS カーネルサンドボックス（Seatbelt / Landlock）は実行中の権限拡張が原則できないため、以下のフローで安全に復旧する。

1. ワーカーが権限不足エラーに遭遇 → `orca orchestration send --type escalation`（または `ask`）で必要なパス／ドメインと理由をランタイム・司令塔へ通知。
2. ランタイムが一時停止し、司令塔経由で人間（またはポリシー）が承認。
3. **worktree は破棄せず維持したまま**、不足分を追加した `nono` 設定でターミナルを再起動して同じ worktree 上の作業を再開する。
4. 汎用的に必要な権限であれば、学びとして記録し自己改善ループで `worker.yaml` への恒久反映を提案する。

### 6.4 ワークフロー完了後の継続修正・コールド再開と履歴引き継ぎ
PR がマージまたはクローズされるまでの間に追加修正や別ワークフロー（テスト追加・レビュー指摘対応等）を実行できるよう、実行リソースのライフサイクルを次のように管理する。

1. **コールド保持**: ワークフロー完了時、ワーカーのターミナルプロセスは閉じてメモリ消費を抑えつつ、**worktree・名前付きセッションの CLI セッション ID・`handover.md`・メトリクス（最終実行時刻・ターン数・コンテキスト使用率）** を保持する。
2. **継続実行 (`--continue-from <run-id>`)**: 後続の修正ワークフローや別ワークフローを `--continue-from <run-id>` 付きで起動すると、既存の worktree と名前付きセッション群を引き継ぐ。セッション再開時は各 CLI のセッション再開機能（例：Claude Code の `--resume`、Codex の `resume` 等）でコールド状態から復元する。複数回の継続実行チェーンでも常に最新のセッション状態を引き継ぐ。
3. **別エージェントへのフォールバック時の履歴補完**: 再開時にレートリミットや障害で別 CLI の候補へフォールバックした場合、元 CLI の会話履歴は直接引き継げないため、最新の `handover.md`（未作成時はブランチの `git log` / `git diff --stat` 要約＋直近ステップ出力）をプロンプト先頭へ自動注入して新品セッションを起動する。
4. **クリーンアップ**: PR がマージまたはクローズされた後、`yesand close <run-id>`（または PR 状態に応じたクリーンアップ）で worktree とセッション状態を一括削除する。

### 6.5 macOS / Linux 両対応と実装言語の設計方針
* **サンドボックス実装差分**: `nono` が macOS (Seatbelt) と Linux (Landlock) を抽象化するため、本フレームワークは OS 固有のサンドボックス API を直接叩かない。`nono run` の起動時は非対話実行・確認プロンプト回避のため常に `--allow-cwd` を付与する（実際の権限はプロファイルの `workdir.access` に従う）。また、`nono` は `NONO_*` 環境変数からも権限を読み取るため、ワーカーの `sandbox.env` およびサンドボックス付き `command` の `env` では `NONO_` で始まる環境変数名を起動前検証および実行時の双方で拒否する。
* **Orca ソケットおよび CLI 読み取りパスの最小許可**:
  * Linux の Landlock ではディレクトリ単位のソケット許可（`--allow-unix-socket-dir`）が再帰的な読み取り許可となり、Orca ユーザーデータディレクトリ内の鍵ファイルが露出する。これを防ぐため、`config.yaml` の `orca.runtime_file`（例: `"${ORCA_USER_DATA_PATH}/orca-runtime.json"`）から起動時に `transports[]` の `kind == "unix"` の `endpoint` を解決し、`--allow-unix-socket <endpoint>` でソケット単体を個別許可する。
  * `orca.sandbox_read_paths` は OS 別マップ `{darwin: [...], linux: [...]}` で定義する。macOS は `Orca.app` 配下と `orca-runtime.json`、Linux は `${ORCA_USER_DATA_PATH}/cli/bin`・`${ORCA_USER_DATA_PATH}/orcad-artifacts`・`${ORCA_USER_DATA_PATH}/orca-runtime.json` の最小 3 パスのみを許可する。
* **ランタイム実装（Go 言語・単一バイナリ `yesand`）**: ツール本体は **Go 言語（CLI フレームワークに `github.com/spf13/cobra` を採用）** で実装し、運用定義ディレクトリから分離された単一のコンパイル済みバイナリ `yesand` として実行する。スクリプト直接実行（JavaScript / TypeScript 等）や定義との同居による改ざんリスクを避けつつ、macOS / Linux 双方で外部ランタイム依存なく同一挙動させる（ファイル読み込みの安全性には `os.Root` 等の OS プリミティブを活用する）。
* **Orca CLI 解決**: Linux 環境では `orca-cli` スキル規約に従い `ORCA_CLI_COMMAND` / `orca-ide` 等を適切に解決する。

### 6.6 Docker リモート実行構成（`orca-yesand`＋`dind` サイドカー・`nono.enabled` 切替）
ホスト OS への影響を抑えつつ複数エージェントと Orca、およびコンテナ内からの Docker 操作を連携させるため、`docker/` 配下に **`orca-yesand` と公式 `docker:dind` サイドカーの 2 コンテナ構成**（`docker/compose.yaml`）を用意する。

* **2 コンテナ構成（エージェント統合＋DinD サイドカー）の理由**: 複数コンテナ（Docker Sandboxes 等）へエージェントを分散させると `orca orchestration` のローカル Unix ソケット連携・worktree 共有・ターミナル監督が複雑化する。そのため、`orca serve`・`yesand`・各 AI エージェント CLI（`claude` / `codex` / `agy` / `hermes`）・`rtk`・`nono`・Docker CLI（Buildx / Compose プラグイン）・Go ツールチェーンは **`orca-yesand` の 1 コンテナ** に統合しつつ、Docker in Docker 用のデーモンだけを公式 `docker:<version>-dind` サイドカーへ分離する。これにより `orca-yesand` 自体は非特権・非 root（`agent`）のまま維持し、ローカルの Orca クライアントからリモート接続する構成を採る。また、他プロジェクトとのリソース名衝突と並列起動時の競合を防ぐため、`docker/compose.yaml` はトップレベルに `name: yesand` を設定し `container_name` を固定しない（既定のコンテナ名は `yesand-orca-yesand-1`・`yesand-dind-1`、`-p` 指定で並列起動可能）。
* **ビルド構成とベースイメージ**: ランタイムベースは Orca 公式ヘッドレス Linux 構成で検証済みの `ubuntu:24.04` とする。マルチステージビルドは `yesand` 本体のビルド（`yesand-builder` ステージ）だけに限定し、その他のツール（Orca・Go ツールチェーン・Docker CLI・各 CLI・AI エージェント・`rtk`・Nix）はすべて最終イメージ（`runtime` ステージ）へ直接インストールする。本 Dockerfile は開発向けであり、イメージサイズ削減よりも、関連ファイルやランタイムの欠落による一部機能不全・障害対応コストの回避を優先するためである。また、開発時の再ビルド時間を短縮するため、Dockerfile 内の命令は **重く変更頻度の低い処理（OS パッケージ・Nix / devbox・基盤ツール等）を前方** に、**更新頻度の高い処理（AI エージェント群・`rtk`、`yesand` バイナリ・`entrypoint.sh` のコピー等）を後方** に配置してビルドキャッシュが効く順序とする。
* **公式手順・公式イメージビルド方法の徹底**: Hermes Agent・`rtk`・Docker CLI・`docker:dind` を含むすべてのツールのインストールには、各プロジェクトの公式手順または公式が提供するコンテナイメージ（およびそのビルド方法）のみを使用する。サプライチェーン攻撃による悪意あるコード混入を防ぐため、サードパーティ製のインストールスクリプトや非公式手順は使用しない。なお、`rtk` はバイナリ導入のみとし、`rtk init -g` は利用者の任意実行とする。
* **バイナリ改ざん耐性と永続化（`PUID`/`PGID` マッピング・`machine-id`・DinD 共有・Hermes Agent のランタイム分離を含む）**: `yesand` や各 CLI・`/opt/Orca`・`/opt/agents`・`/opt/hermes`・`/usr/libexec/docker` は `root:root` 所有かつグループ／その他書き込み不可（`go-w`）でコンテナイメージ層に配置し、ビルド最終層で条件違反がないことを自動検査する。イメージの `ENV PATH` もシステムおよびイメージ層（`/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/opt/hermes/bin:/opt/Orca/resources/bin:/usr/local/go/bin`）を先頭、利用者書き込み可能領域（Nix・`/home/agent/.local/bin`）を末尾に配置し、同名コマンドの乗っ取りを防止する。ホスト側ディレクトリのマウント時に UID/GID を合わせられるよう、起動時の環境変数 `PUID` / `PGID`（未指定時は既定 `1001` / `1001`、`0`・不正値・使用中のシステムアカウント（1000 未満）は拒否、一般アカウント（1000 以上、例: `ubuntu`）との衝突時は削除して割り当て）に応じて、`entrypoint.sh`（bash＋Ubuntu 標準コマンドのみ。Python 等の追加ランタイムやワークフロー用 Go バイナリ `yesand` へは依存させない）が `agent` ユーザーの UID/GID とボリューム内（`/home/agent`・`/nix`・`/var/lib/hermes-install-state`）の所有権を付け替えたうえで（`find -P -xdev`・`chown -h` によるシンボリックリンク非追従・マウント境界越え防止、`PUID`/`PGID` 変更時の既存ボリューム自動付け替え。コンテナは長時間稼働が基本であり、追加ランタイム依存を避ける方針を優先して、`restart: unless-stopped` による自動再起動時を含めシェルコマンドによる付け替えに残る理論上の TOCTOU は既知制約として許容する）、`setpriv --reuid=agent --regid=agent --init-groups --inh-caps=-all` で非 root ユーザー `agent` へ権限降格して以降の初期化および Orca サーバーを実行する。`security_opt: no-new-privileges:true` を維持して `setuid` やファイルケーパビリティによる権限昇格を無効化する。`ORCA_INSTANCE_ID`・`machine-id`・認証情報・運用定義・ワークスペースは `/home/agent` の永続ボリューム（`orca-home`）へ保存し、コンテナを破棄・再作成しても維持する。
  * **`machine-id` の永続化とボリューム排他**: `/etc/machine-id`（および `/var/lib/dbus/machine-id`）は永続ボリューム上の `/home/agent/.config/yesand/machine-id` へのシンボリックリンクとし、初回起動時に一度だけ生成する。Orca（`orcad`）のインスタンスロックおよび資格情報ストアは `machine-id` に紐づくため、イメージ再ビルド後も ID を不変に保つことで残存ロックによる起動失敗や資格情報の分断を防ぐ。また、同一ボリュームを複数 `orca-yesand` コンテナで同時に使うと `machine-id` 一致かつ PID 名前空間分離により `orcad` が稼働中ロックを誤判定するおそれがあるため、`entrypoint.sh` が `/home/agent/.config/yesand/volume.lock` を `flock` で排他保持し、1 ボリュームにつき `orca-yesand` は 1 コンテナのみ起動可能とする（`dind` は `orca-home` のうち `orca/workspaces` サブパスのみを共有）。
  * **Docker in Docker（`dind` サイドカー）の接続と制約**: `dind` は公式イメージ要件どおり `privileged: true` で起動し、`orca-yesand` は `network_mode: "service:dind"` で同一ネットワーク名前空間を共有する（Orca ポート `${ORCA_PORT:-6769}` の公開は `dind` 側へ配置し、Docker デーモンの `2376` はホストへ公開しない）。新規ボリュームでも `dind` が `orca-home` の `orca/workspaces` サブパスを確実にマウントできるよう、起動前にワンショット初期化サービス `orca-home-init`（同一 `yesand` イメージで `entrypoint.sh` の root 段階準備と `/home/agent/orca/workspaces` 作成のみ行って終了、`orca-yesand` 稼働中でロック取得不可時は何もせず成功終了）を実行し、`orca-home-init` → `dind`（healthy）→ `orca-yesand` の順に起動する。`orca-yesand` からは TLS（`DOCKER_HOST=tcp://localhost:2376`、`DOCKER_TLS_VERIFY=1`、`DOCKER_CERT_PATH=/certs/client`、クライアント証明書は読み取り専用マウント、`dind-certs-ca`・`dind-data` もボリューム永続化）で接続し、内側コンテナが `-p 127.0.0.1::<port>` 等で公開したポートへ `127.0.0.1:<port>` で直接到達可能とする。ワークスペースおよび一時ディレクトリの bind mount（`docker run -v`・`docker compose`）を成立させるため、`orca-home` の `orca/workspaces` サブパス（Orca 既定ワークスペース）を `/home/agent/orca/workspaces` へ、`tmpfs` の共有ボリューム `docker-shared-tmp`（`mode=1777`、`nocopy: true`）を両方の `/tmp` へ共有する（`entrypoint.sh` は `Xvfb` 起動前に `/tmp/.X99-lock`・`/tmp/.X11-unix/X99` を削除）。既知の制約として、`/certs/client` 鍵を読める `orca-yesand` 内プロセス（エージェント、および Orca ソケット経由の既知制約によりサンドボックス内ワーカーも間接的に）は特権 `dind` デーモンの管理権限を持つ点、`/tmp` がメモリ上の `tmpfs` である点、内側コンテナが `root` で作成したファイル・ディレクトリは `root` 所有になる点（`--user "$(id -u):$(id -g)"` 推奨）を許容・明記する。
  * **Hermes Agent のランタイム分離**: 公式 Dockerfile の手順（Immutable install tree 構成）をマルチステージを使わず `runtime` ステージ内で順に実行し、ランタイム（sealed venv・ツール・フロントエンド一式）をイメージ層の `/opt/hermes` に配置して `ARG` でバージョンを固定する。一方、ユーザー設定・認証・セッション・メモリ等のデータ（`HERMES_HOME=/home/agent/.hermes`）のみを永続ボリュームへ保存する。なお、Hermes のツール（node・chromium などのバイナリ）はイメージ内の `/opt/hermes/tools` を優先して使い、イメージに無い版のツールに限り永続ボリューム上の `HERMES_HOME/tools` にあるものも使われる（利用者が `hermes pm install <tool>` で明示的に追加したもの、および以前の環境で保存されたものを含む。遅延インストールは無効化しているため、自動では追加されない）。
* **`config.yaml` の `nono.enabled` 切替**: Docker の既定 seccomp やカーネル設定によりコンテナ内で Linux Landlock が使えない場合に備え、`config.yaml` に `nono.enabled`（真偽値、省略時は `true` 扱い。テンプレートには `enabled: true` を明記）を設ける。`nono.command` は `nono.enabled: true` のときのみ必須とする。`nono.enabled: false` 指定時の挙動は次のとおりとする：
  * 実行開始時に「`nono` 無効: パス・通信制限は効きません」と 1 回警告を出力する。
  * ワーカーは `nono run` でラップせず、絞った環境変数（`env -i`）＋ `PATH` ラッパー（shim）で起動する。
  * サンドボックス付き `command` も `nono` なしで実行するが、最小限の環境変数・`TMPDIR`・実行後の `.git` 改ざん検査は維持する。
  * `secrets_proxy: true` のワーカーは警告のみ出力して起動する（認証情報の代替注入は行わない）。
  * エスカレーションの承認フローは維持する（再起動は行うが、追加権限は実質的に効かない）。
  * `nono` 無効時はプロファイルによる書き込み制限が効かないため、すべてのワーカーを worktree へ書き込めるものとして扱う（`yesand validate` および実行時排他の双方で、並列 `group` への複数ワーカー配置を禁止する）。
  * `allowed_diff_paths`・ワークフロー検証は引き続き有効とする。

---

## 7. 自己改善ループ（知見蓄積・キュレーション）設計

```mermaid
flowchart LR
    W["ワーカー作業完了"] -- "非自明な学びを追記" --> Raw["knowledge/raw/\n(生の学び)"]
    Raw -- "件数閾値超過 or 明示起動" --> Cur["キュレーター起動\n(workers/curator)"]
    Cur -- "重複統合・体系化" --> Curated["knowledge/curated/\n(整理済み知見)"]
    Cur -- "頻出パターン検出" --> Prop["改善提案\n(worker / workflow / prompt 更新案)"]
    Prop -- "承認（またはレビューPR）" --> Repo["管理リポジトリ更新"]
    Repo -. "次回起動ワーカーに自動反映" .-> W
```

* **生の学び (`knowledge/raw/`)**: 共通プロンプト（`prompts/common.md`）により、再現性があり非自明な知見（環境特有の罠、不足していた権限・ドメイン、繰り返し発生したエラー等）を記録する。
* **キュレーター (`workers/curator`)**: オンデマンド起動し、書き込み権限は `knowledge/` 配下のみに制限する。
* **安全弁**: `workers/` や `workflows/` の書き換えは直接行わず、改善提案または本管理リポジトリへの PR として提示する。

---

## 8. 将来拡張（Orca Bots 連携）

入口（司令塔との対話方法）と実行層（`yesand` バイナリ＋運用定義ディレクトリ）を分離しているため、将来的に **Orca Bots** を導入する場合も、運用定義ディレクトリを向いた Bot に司令塔ロールを割り当てるだけで Slack / GitHub Issue / 定期実行（Automations）へそのまま拡張できる。

---

## 9. 技術検証（PoC）・将来課題

1. **`nono` × Orca ソケット通信の最小許可設定（PoC）**
   * `nono` サンドボックス内のワーカーから `orca orchestration`（`worker_done` / `ask` / `escalation`）が正常に疎通するための最小許可パス・ソケット設定を macOS / Linux それぞれで確認する。
2. **複数 CLI の認証方式と `nono` の整合性確認（PoC）**
   * API キー方式（`nono` ファントムトークン）と、サブスク OAuth 認証ファイル方式（Claude Code / Codex 等）それぞれで、`nono` 下での起動・通信が成立する設定を実環境で確認する。
3. **macOS / Linux 双方での `nono` プロファイル互換性（PoC）**
   * 同一の `worker.yaml` から生成した `nono` 設定が両 OS で意図どおりにパス制限・通信遮断できることを確認する。
4. **Orca 側の制限付き報告経路（将来課題）**
   * 現在は Orca 仕様変更への耐性を優先し、サンドボックス内から Orca ソケットへのアクセスを許可している。将来 Orca 側でグローバル権限ソケットと分離された報告専用経路が提供された場合は、そちらへ移行する。
