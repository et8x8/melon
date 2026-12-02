# YAML 定義リファレンス

本フレームワークで記述するすべての YAML 定義ファイル（`agents/`・`workers/`・`workflows/`・`steps/`）およびマシン固有のローカル設定（`config.local.yaml`）のパラメータ一覧と記述例をまとめたユーザー向けリファレンスです。

ネストしたオブジェクト（構造体）は親テーブルに埋め込まず、ページ後半の [10. 共通オブジェクト型一覧](#10-共通オブジェクト型一覧) に独立した型として定義しています。型名リンクからそのまま各フィールドの定義へ移動できます。

## 目次

1. [全体像（ディレクトリと依存関係）](#1-全体像ディレクトリと依存関係)
2. [共通：先頭 YAML ヘッダ（第 1 ドキュメント）](#2-共通先頭-yaml-ヘッダ第-1-ドキュメント)
3. [エージェント定義](#3-エージェント定義)
4. [ワーカー定義](#4-ワーカー定義)
5. [ワークフロー定義](#5-ワークフロー定義)
6. [再利用ステップ定義](#6-再利用ステップ定義)
7. [ステップ種別リファレンス](#7-ステップ種別リファレンス)
   - [7.1 全ステップ共通パラメータ](#71-全ステップ共通パラメータ)
   - [7.2 `type: worker`](#72-type-worker)
   - [7.3 `type: command`](#73-type-command)
   - [7.4 `type: step`](#74-type-step)
   - [7.5 `type: group`（入れ子ステップ）](#75-type-group入れ子ステップ)
   - [7.6 `type: session`（会話のクリア・圧縮）](#76-type-session会話のクリア圧縮)
   - [7.7 `type: human_approval`](#77-type-human_approval)
8. [式言語・変数・クォート規則](#8-式言語変数クォート規則)
9. [対象プロジェクトの解決（Orca 連携）とローカル設定（`config.local.yaml`）](#9-対象プロジェクトの解決orca-連携とローカル設定configlocalyaml)
10. [共通オブジェクト型一覧](#10-共通オブジェクト型一覧)

---

## 1. 全体像（ディレクトリと依存関係）

本フレームワークの定義ファイルは、役割ごとに最上位ディレクトリへ分けて管理します。

### ディレクトリの役割

| ディレクトリ | 名称 | 役割 |
|---|---|---|
| **`workflows/`** | ワークフロー定義 | ユーザーが直接実行するエントリポイント。対象リポジトリや全体の処理フローを定義します（他からの再呼び出し不可）。 |
| **`steps/`** | 再利用ステップ定義 | `workflows/` や他の `steps/` から呼び出して使い回す複合処理の部品（例：実装→検証→commit）。単体での直接実行は不可。 |
| **`workers/`** | ワーカー定義 | 実作業を行う AI ワーカーの権限（サンドボックス・禁止コマンド・許可変更パス）やプロンプト構成、戻り値スキーマを定義します。 |
| **`agents/`** | エージェント定義 | 「実装用（`coder`）」「レビュー用（`reviewer`）」などの目的別に、使う AI CLI・モデル・フォールバック候補リストを定義します。 |
| **`prompts/`** | プロンプト部品 | 複数のワーカーやエージェント候補から参照して連結・再利用する Markdown 形式の指示文部品を置きます。 |
| **`config.local.yaml`** | ローカル運用設定（Git 管理外） | ワークフロー実行確定時の自動コミット／自動 push 方針など、マシン固有の設定を保持します（`.gitignore` 対象）。 |

※ 対象となる外部 Git リポジトリは手動ファイルではなく **Orca（`orca repo list`）から自動取得** し、各プロジェクトの要約インデックスは `.state/projects-index/`（Git 管理外のローカルキャッシュ）に保持します。

### 定義ファイル間の依存関係

```mermaid
flowchart TB
    WF["workflows/\nワークフロー定義\n（実行エントリポイント）"]
    ORCA["Orca 管理リポジトリ\n（orca repo list で自動取得）"]
    ST["steps/\n再利用ステップ定義"]
    WK["workers/\nワーカー定義"]
    AG["agents/\nエージェント定義\n（フォールバック候補）"]
    PR["prompts/\nプロンプト部品 (.md)"]

    WF -- "workspace.project" --> ORCA
    WF -- "uses" --> ST
    ST -- "uses（循環禁止）" --> ST
    WF -- "sessions[].worker" --> WK
    WK -- "agent" --> AG
    WK -- "prompts" --> PR
    AG -- "candidates[].prompts" --> PR
```

---

## 2. 共通：先頭 YAML ヘッダ（第 1 ドキュメント）

### 概要

* `agents/`・`workers/`・`workflows/`・`steps/` のすべての定義ファイルは、**マルチドキュメント YAML**（`---` で区切られた 2 つのドキュメント）で記述します。
* 第 1 ドキュメント（先頭 YAML ヘッダ）に概要メタデータを置き、第 2 ドキュメントに本体定義を記述します。
* 司令塔 AI や `yesand catalog` は第 1 ドキュメントだけを読み込んで全体構造を把握します。

### パラメータ

| パラメータ | 選択肢・既定値 | 説明 |
|---|---|---|
| **`id`**<br>`文字列` / **必須** | — | 定義の一意な識別子。ファイル名（拡張子 `.yaml` 除く）と一致させます。 |
| **`kind`**<br>`文字列` / **必須** | **選択肢:**<br>• `agent`<br>• `worker`<br>• `workflow`<br>• `step` | 定義の種別。配置ディレクトリ（`agents/`・`workers/`・`workflows/`・`steps/`）と一致させる必要があります。 |
| **`name`**<br>`文字列` | — | 人間が読むための表示名（確認用 HTML やカタログ一覧に表示されます）。 |
| **`description`**<br>`文字列` | — | 役割や用途の簡潔な説明。司令塔 AI が再利用候補を探す際の判断材料になります。 |
| **`tags`**<br>`文字列の配列` | 既定値: `[]` | 検索・分類用のタグ（例：`[go, implement, lint]`）。 |
| **`inputs`**<br>`文字列の配列` | 既定値: `[]` | `workflow` / `step` で受け取る入力パラメータ名の要約一覧。 |
| **`outputs`**<br>`文字列の配列` | 既定値: `[]` | `worker` / `workflow` / `step` が返す出力キー名の要約一覧。 |

### 記述例

```yaml
---
id: implement-go
kind: step
name: Go 実装・品質検証ステップ
description: Go の実装後に fmt・vet・test を機械検証し、NG なら差し戻して commit する
tags: [go, implement, lint, test]
inputs: [task_spec, review_feedback, commit_message]
outputs: [commit_sha]
---
# ここから第 2 ドキュメント（本体定義）
max_steps: 40
steps:
  ...
```

---

## 3. エージェント定義

### 概要

* **配置先**: `agents/<id>.yaml`
* 「実装用（`coder`）」「レビュー用（`reviewer`）」「セキュリティレビュー用（`security-reviewer`）」など、**目的別のエージェント候補リスト** を定義します。
* 複数候補を優先順に並べておくことで、レートリミットや API 障害・起動不可時に自動的に次の候補へフォールバックできます。

### パラメータ

| パラメータ | 選択肢・既定値 | 説明 |
|---|---|---|
| **`candidates`**<br>[AgentCandidate](#agentcandidate) の配列 / **必須** | 1 件以上必須 | 優先順に試行するエージェント候補の配列。先頭から実行可能な候補を採用します。 |

### 注意事項

* **フォールバック対象**: レートリミット（429 / usage limit / quota exhausted）、API 障害（5xx / タイムアウト）、CLI 未導入・認証切れ・起動失敗（`agent_readiness` タイムアウト等）。
* **フォールバック対象外**: ワーカーが正常動作したうえでのタスク失敗報告、`allowed_diff_paths` 違反、`outputs` スキーマ違反、サンドボックスによる正当な操作拒否。これらはワークフローの `on_failure` や差し戻し遷移で扱います。
* 全候補が利用不可だった場合、試行履歴と最後のエラー理由を記録してステップ失敗（`failure`）となります。

### 記述例

```yaml
---
id: coder
kind: agent
name: 実装用エージェント
description: 日常的なコード実装・修正向けの候補リスト（Claude 優先、障害・レートリミット時は Codex へフォールバック）
tags: [coding, implement]
---
candidates:
  - cli: claude
    model: "claude-sonnet-4-6"
    effort: "medium"
    network_allow_domains:
      - "api.anthropic.com"
    prompts:
      - prompts/claude-style.md
  - cli: codex
    model: "gpt-5.4"
    effort: "high"
    network_allow_domains:
      - "api.openai.com"
    prompts:
      - prompts/codex-style.md
```

---

## 4. ワーカー定義

### 概要

* **配置先**: `workers/<id>.yaml`
* 実際にタスクを遂行するワーカーの **実行主体（エージェント）・プロンプト構成・サンドボックス権限・禁止コマンド・変更許可パス・構造化戻り値** を定義します。
* 実行順序や検証コマンド、差し戻し回数はワーカーではなく `workflows/`・`steps/` 側で定義します。

### パラメータ

| パラメータ | 選択肢・既定値 | 説明 |
|---|---|---|
| **`agent`**<br>`文字列` \| [InlineAgent](#inlineagent) / **必須** | — | 次の 2 形式のいずれか一方を指定します。<br>1. **目的別参照（文字列）**: `agents/coder` のように `agents/` 配下を参照（フォールバック候補込み）。<br>2. **単一直接指定（[InlineAgent](#inlineagent)）**: インラインで `cli` / `model` / `effort` を直接指定。 |
| **`prompts`**<br>(`文字列` \| [PromptItem](#promptitem)) の配列 | 既定値: `[]` | ワーカーへ渡すプロンプトの配列。指定順に改行区切りで文字列連結されます。文字列は管理リポジトリからの相対ファイルパスとして扱われます。 |
| **`sandbox`**<br>[WorkerSandbox](#workersandbox) | — | `nono` サンドボックスの隔離設定（macOS Seatbelt / Linux Landlock 共通記述）。 |
| **`command_policy`**<br>[CommandPolicy](#commandpolicy) | — | `PATH` ラッパー（shim）によるコマンド制限設定。 |
| **`allowed_diff_paths`**<br>`文字列の配列` | 既定値: 未指定（検査なし） | 変更を許可するファイルパス（glob 形式、例：`**/*.go`）。未指定時は差分検査をスキップ、空配列 `[]` は一切の変更を禁止します。範囲外の変更があれば完了時に機械検出して失敗とします。 |
| **`outputs`**<br>`マップ<フィールド名, `[OutputFieldSpec](#outputfieldspec)`>` | 既定値: `{}` | ワーカーが返却する構造化戻り値（`output.json`）のスキーマ定義。キー名がフィールド名になります。 |

### 注意事項

* **単一直接指定時の通信ドメイン**: `agent` をインラインで直接指定する場合は、その AI の API ドメイン（例：`api.openai.com`）も `sandbox.network_allow_domains` に記載してください。
* **作業ディレクトリの隔離**: 書き込みを行うワーカーは、並列実行の `group` 内に 2 つ以上同居させないでください（同一 worktree で競合するため起動前検証でエラーになります）。

### 記述例

#### `agents/` 参照を使う実装ワーカー（`workers/go-programmer.yaml`）

```yaml
---
id: go-programmer
kind: worker
name: Go プログラマー
description: Go の実装・修正を担当するワーカー
tags: [go, implement]
---
agent: agents/coder

prompts:
  - prompts/common.md
  - prompts/go-programmer.md

sandbox:
  read_allow:
    - "${WORKTREE}"
    - "${GOPATH}/pkg/mod"
  write_allow:
    - "${WORKTREE}"
    - "${GOCACHE}"
  network_allow_domains:
    - "proxy.golang.org"
  secrets_proxy: true

command_policy:
  deny_commands:
    - "git push"
    - "git reset --hard"
    - "git rebase"
    - "rm -rf"

allowed_diff_paths:
  - "**/*.go"
  - "go.mod"
  - "go.sum"

outputs: {}
```

#### 単一直接指定＋構造化戻り値を持つ読み取り専用ワーカー（`workers/code-inspector.yaml`）

```yaml
---
id: code-inspector
kind: worker
name: コード検査ワーカー (Codex)
description: 指定観点でコードを検査し、構造化された判定結果を返す読み取り専用ワーカー
tags: [review, inspect, codex]
outputs: [no_duplicate_logic, matching_function_count, summary]
---
agent:
  cli: codex
  model: "gpt-5.4"
  effort: "high"

prompts:
  - prompts/common.md
  - prompts/code-inspector.md
  - inline: "回答は簡潔な日本語で記載してください。"

sandbox:
  read_allow: ["${WORKTREE}"]
  write_allow: []
  network_allow_domains: ["api.openai.com"]
  secrets_proxy: true

command_policy:
  deny_commands: ["git push", "rm"]

allowed_diff_paths: []

outputs:
  no_duplicate_logic:
    type: boolean
    description: "重複処理が存在しないこと"
  matching_function_count:
    type: integer
    description: "指定条件に一致する関数の数"
  summary:
    type: string
    description: "検査結果の要約と指摘箇所"
```

---

## 5. ワークフロー定義

### 概要

* **配置先**: `workflows/<id>.yaml`
* `yesand run <id>` で直接実行する **エントリポイント専用のワークフロー** を定義します。
* 対象リポジトリの worktree 準備、ユーザーからの入力パラメータ（`inputs`）、ステップの遷移・分岐・上限ステップ数（`max_steps`）を制御します。

### パラメータ

| パラメータ | 選択肢・既定値 | 説明 |
|---|---|---|
| **`model`**<br>`文字列` | 既定値: `""` | このワークフロー配下のセッションに適用する既定モデル（優先順位：`sessions.<name> > workflow > agent > CLI既定`）。 |
| **`effort`**<br>`文字列` | 既定値: `""` | このワークフロー配下のセッションに適用する既定 `effort`（優先順位は `model` と同じ）。 |
| **`max_steps`**<br>`整数` | ランタイム既定値あり | このファイル内での最大実行ステップ数。無限ループによるトークン消費を防ぐため、超過時は強制的に **失敗（`failure`）** で終了します。 |
| **`workspace`**<br>[WorkspaceSpec](#workspacespec) | — | 作業用 Git worktree の準備方法。 |
| **`sessions`**<br>`マップ<セッション名, `[SessionSpec](#sessionspec)`>` | 既定値: `{}` | このワークフローおよび呼び出し先 `steps/` で使用するすべてのセッションの実体定義。各セッションに `worker`・任意の `model` / `effort`・`max_retries` を 1 箇所で紐づけます。 |
| **`inputs`**<br>`マップ<パラメータ名, `[InputSpec](#inputspec)`>` | 既定値: `{}` | 実行時（および対話時）にユーザーから受け取る入力パラメータ定義。 |
| **`outputs`**<br>`マップ<出力名, 文字列>` | 既定値: `{}` | ワークフロー完了時に外部へ公開する出力値（値は `${...}` 式）。PR URL や最終コミット SHA などを指定します。 |
| **`steps`**<br>[ステップ定義](#7-ステップ種別リファレンス) の配列 / **必須** | 1 件以上必須 | 実行するステップの一覧。先頭のステップから開始します。 |

### 注意事項

* `workflows/` 配下の定義はエントリポイント専用であり、他の `workflows/` や `steps/` から `uses` で再呼び出しすることはできません（起動前検証でエラーになります）。
* 各ステップで `on_success` を省略した場合は、配列内の次のステップへ進みます（最後のステップなら `finish: success`）。

### 記述例

```yaml
---
id: feature-pr
kind: workflow
name: 機能実装〜検査〜PR作成
description: Go 実装・コード検査・承認・PR 作成までを一貫して行う標準ワークフロー
tags: [go, pr, feature]
inputs: [project, task_spec, require_human_approval]
outputs: [pr_url]
---
model: "claude-sonnet-4-6"
effort: "medium"
max_steps: 30

workspace:
  project: "${inputs.project}"

sessions:
  implementer:
    worker: go-programmer
    max_retries: 3
  inspector:
    worker: code-inspector
    model: "gpt-5.4"
    effort: "high"

inputs:
  project:
    required: true
    description: 対象プロジェクト ID
  task_spec:
    required: true
    description: 実装してほしい機能・修正内容
  require_human_approval:
    type: boolean
    default: true
    description: PR 作成前に人間の承認を挟むか

outputs:
  pr_url: "${steps.publish.outputs.pr_url}"

steps:
  - id: implement
    type: step
    uses: steps/implement-go
    max_retries: 2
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
        next: implement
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
      title: "${inputs.task_spec}"
    on_success: { finish: success }
    on_failure: { finish: failure }
```

---

## 6. 再利用ステップ定義

### 概要

* **配置先**: `steps/<id>.yaml`
* `workflows/` または他の `steps/` から `type: step`（`uses: steps/<id>`）で呼び出される **再利用可能な複合ステップ** を定義します。
* 単体での直接実行はできません。

### パラメータ

`workspace` を除き、`workflows/<id>.yaml` と同じトップレベルパラメータを使用します。

| パラメータ | 選択肢・既定値 | 説明 |
|---|---|---|
| **`max_steps`**<br>`整数` | ランタイム既定値あり | **このファイル内での最大実行ステップ数**。超過時は当該ステップを強制的に **失敗（`failure`）** として呼び出し元へ返します。 |
| **`sessions`**<br>`文字列の配列` | 既定値: `[]` | この再利用ステップが呼び出し元（`workflows/`）に要求するセッション名の一覧（例：`[implementer, reviewer]`）。呼び出し元がすべてを満たしていない場合は起動前検証エラーになります。 |
| **`inputs`**<br>`マップ<パラメータ名, `[InputSpec](#inputspec)`>` | 既定値: `{}` | 呼び出し元の `with` から受け取る入力パラメータ定義。 |
| **`outputs`**<br>`マップ<出力名, 文字列>` | 既定値: `{}` | 呼び出し元へ公開する戻り値（値は `${...}` 式）。呼び出し元からは `${steps.<step_id>.outputs.<key>}` で参照できます。 |
| **`steps`**<br>[ステップ定義](#7-ステップ種別リファレンス) の配列 / **必須** | 1 件以上必須 | 内部で実行するステップ配列。 |

### 注意事項

* `steps/` から別の `steps/` を呼び出すことは可能ですが、**循環参照（例：`A → B → A`）は禁止**されており起動前検証でエラーになります。
* `workspace` および各セッションの `worker` / `model` / `effort` / `max_retries` は呼び出し元の `workflow` 側で定義するため、`steps/` 側には記述しません。

### 記述例

```yaml
---
id: implement-go
kind: step
name: Go 実装・品質検証ステップ
description: 実装 → gofmt → vet/test 並列検証 → 失敗時差し戻し → commit
tags: [go, implement, test]
inputs: [task_spec, commit_message]
outputs: [commit_sha]
---
max_steps: 20

sessions:
  - implementer

inputs:
  task_spec:
    required: true
    description: 実装内容
  commit_message:
    default: "AI エージェントによる実装"

outputs:
  commit_sha: "${steps.head.stdout}"

steps:
  - id: implement
    type: worker
    session: implementer
    prompt: "${inputs.task_spec}"
    on_success: { next: format }
    on_failure: { finish: failure }

  - id: format
    type: command
    cmd: "gofmt -l -w ."
    sandbox: true
    on_success: { next: quality_checks }
    on_failure: { next: maybe_compact }

  - id: quality_checks
    type: group
    execution: parallel
    steps:
      - id: vet
        type: command
        cmd: "go vet ./..."
        sandbox: true
      - id: test
        type: command
        cmd: "go test ./..."
        sandbox: true
    on_all_succeeded: { next: head }
    on_some_succeeded: { next: maybe_compact }
    on_all_failed: { next: maybe_compact }

  - id: maybe_compact
    type: session
    session: implementer
    action: compact
    when: "sessions.implementer.context_usage_percent >= 70 || sessions.implementer.idle_minutes >= 60"
    on_success: { next: fix }

  - id: fix
    type: worker
    session: implementer
    prompt: |
      以下の検証エラーを修正してください。
      ${coalesce(steps.format.errors, '')}
      ${coalesce(steps.quality_checks.errors, '')}
    on_success: { next: format }
    on_failure: { finish: failure }

  - id: head
    type: command
    cmd: "git rev-parse HEAD"
    on_success: { finish: success }
    on_failure: { finish: failure }
```

---

## 7. ステップ種別リファレンス

### 7.1 全ステップ共通パラメータ

すべての `type` で共通して指定できるパラメータです。

| パラメータ | 選択肢・既定値 | 説明 |
|---|---|---|
| **`id`**<br>`文字列` / **必須** | — | 同一ファイル内で一意のステップ識別子。遷移先 `next` や `${steps.<id>....}` の参照名になります。 |
| **`type`**<br>`文字列` / **必須** | **選択肢:**<br>• `worker`<br>• `command`<br>• `step`<br>• `group`<br>• `session`<br>• `human_approval` | ステップの実行種別。 |
| **`description`**<br>`文字列` | — | ステップの説明（確認用 HTML にも表示されます）。 |
| **`when`**<br>`文字列` \| `真偽値` | 既定値: `true` | 実行条件式。偽と評価された場合はステップを実行せず **スキップ（`status: skipped`、成功扱い）** します。 |
| **`on_success`**<br>[TransitionAction](#transitionaction) | 次のステップへ進む | 成功時の遷移先。 |
| **`on_failure`**<br>[TransitionAction](#transitionaction) | `{ finish: "failure" }` | 失敗時の遷移先。 |
| **`transitions`**<br>[ConditionalTransition](#conditionaltransition) の配列 | — | 戻り値や条件式による多岐分岐リスト。上から順に評価し、最初に一致した遷移を実行します。 |

---

### 7.2 `type: worker`

#### 概要
`workflows/` の `sessions:` で宣言されたセッション（ワーカー）を Orca の隔離ターミナル上で実行し、タスクを遂行します。

#### パラメータ

| パラメータ | 選択肢・既定値 | 説明 |
|---|---|---|
| **`session`**<br>`文字列` / **必須** | — | 実行するセッション名（`workflows/` の `sessions:` で定義、または `steps/` の `sessions:` で要求宣言された名前）。同じ名前を指定すると複数 `steps/` を跨いだり `--continue-from` 後の継続実行でも同一 AI セッションを再利用します。 |
| **`prompt`**<br>`文字列` / **必須** | — | このステップでワーカーに与えるタスク指示（`${...}` 変数展開に対応）。 |
| **`count_as_retry`**<br>`真偽値` | 既定値: `true` | 既存セッションの 2 回目以降の実行時のみ有効。`true` なら `sessions.<name>.max_retries` の差し戻し回数に加算、`false` なら追加指示扱いとしてカウントしません（`max_steps` には常に計上）。 |
| **`timeout_minutes`**<br>`数値` | ランタイム既定値 | ワーカー応答のタイムアウト時間（分）。 |

#### 注意事項
* `worker`・`model`・`effort`・`max_retries` は `type: worker` ステップには記述せず、`workflows/` の `sessions.<name>` で一元管理します。これにより、同一セッションに対して異なるワーカーやモデルが混在する矛盾を防ぎます。
* ワークフロー完了後の継続実行（`--continue-from`）では、保持されていた CLI セッション ID からコールド再開されます。再利用時に別エージェントへフォールバックして会話履歴を引き継げない場合は、最新の `handover.md`（未作成時はブランチ差分要約）がプロンプト先頭へ自動注入されます。

#### 戻り値（`${steps.<id>....}`）

| キー | 型 | 説明 |
|---|---|---|
| `status` | `文字列` | `success` / `failure` / `skipped` |
| `outputs` | `マップ` | ワーカーが `output.json` に書き出した構造化戻り値（`worker.yaml` の `outputs` スキーマで検証済み）。 |
| `errors` | `文字列` | 失敗時・検証エラー時の要約メッセージ。 |

---

### 7.3 `type: command`

#### 概要
LLM を介さず、シェルコマンドを決定論的に実行します（フォーマッタ・lint・テスト・Git 操作・PR 作成など）。

#### パラメータ

| パラメータ | 選択肢・既定値 | 説明 |
|---|---|---|
| **`cmd`**<br>`文字列` / **必須** | — | 実行するシェルコマンド。`${...}` は自動でシェルクォートされます（引用符で囲まないでください）。シェル自身の環境変数展開は `$${VAR}` または `$VAR` と書きます。 |
| **`sandbox`**<br>`真偽値` \| [CommandSandbox](#commandsandbox) | 既定値: `false` | ワーカーが書いたコードを実行するコマンド（テスト・ビルド・lint 等）には必ず指定します。<br>• `true`: `nono` 内で worktree 読み書きのみ許可・外部通信遮断・最小環境変数で実行。<br>• [CommandSandbox](#commandsandbox): パスや通信ドメインを細かく指定。 |
| **`env`**<br>`マップ<変数名, 文字列>` | 既定値: `{}` | コマンドに渡す環境変数（値に `${...}` 式を使用可）。 |
| **`cwd`**<br>`文字列` | 既定値: `${WORKTREE}` | コマンドの作業ディレクトリ。 |
| **`timeout_seconds`**<br>`数値` | ランタイム既定値 | コマンド実行のタイムアウト時間（秒）。 |

#### 注意事項
* **セキュリティ原則**: ワーカーが書いたコードや対象リポジトリ設定を実行し得るコマンド（`go test`, `go vet`, `gofmt`, `git add` 等）には必ず `sandbox` を付けます。`sandbox` を付けないのは `git push` や `gh pr create` のような決定的な操作だけに限定してください。

#### 戻り値（`${steps.<id>....}`）

| キー | 型 | 説明 |
|---|---|---|
| `status` | `文字列` | 終了コード `0` なら `success`、非 `0` なら `failure`。 |
| `exit_code` | `整数` | コマンドの終了コード。 |
| `stdout` | `文字列` | 標準出力。 |
| `stderr` | `文字列` | 標準エラー出力。 |
| `errors` | `文字列` | 失敗時のエラー要約（差し戻しプロンプトへの埋め込み用）。 |

---

### 7.4 `type: step`

#### 概要
`steps/<id>.yaml` に定義された再利用ステップを呼び出します。

#### パラメータ

| パラメータ | 選択肢・既定値 | 説明 |
|---|---|---|
| **`uses`**<br>`文字列` / **必須** | — | 呼び出す再利用ステップのパス（例：`steps/implement-go`）。`workflows/` の指定は不可。 |
| **`sessions`**<br>`マップ<要求セッション名, 呼び出し元セッション名>` | 省略時は同名自動紐づけ | 呼び出し先が要求するセッション名に対して、別名のセッションを割り当てたい場合のみ指定します（例：`{ implementer: backend-implementer }`）。 |
| **`with`**<br>`マップ<パラメータ名, 任意>` | 既定値: `{}` | 呼び出し先の `inputs` に渡すパラメータ（値に `${...}` 式を使用可）。 |
| **`max_retries`**<br>`整数` | — | このステップへの差し戻し（再実行）上限回数。 |

#### 戻り値（`${steps.<id>....}`）

| キー | 型 | 説明 |
|---|---|---|
| `status` | `文字列` | 呼び出し先ステップの最終結果（`success` / `failure` / `skipped`）。 |
| `outputs` | `マップ` | 呼び出し先ステップの `outputs` で公開された値。 |
| `errors` | `文字列` | 失敗時のエラー要約。 |

---

### 7.5 `type: group`（入れ子ステップ）

#### 概要
複数の子ステップ（`steps`）を入れ子にして順次または並列に実行し、集約結果（全て成功 / 一部成功 / 全て失敗）に応じて分岐します。

#### パラメータ

| パラメータ | 選択肢・既定値 | 説明 |
|---|---|---|
| **`execution`**<br>`文字列` | **選択肢:**<br>• `sequential`<br>• `parallel`<br>既定値: `sequential` | 子ステップの実行方式。 |
| **`steps`**<br>[ステップ定義](#7-ステップ種別リファレンス) の配列 / **必須** | 1 件以上必須 | 入れ子で実行する子ステップ配列（`group` のさらなる入れ子も可）。 |
| **`on_all_succeeded`**<br>[TransitionAction](#transitionaction) | 次のステップへ進む | 子ステップが **すべて成功**（またはスキップ）したときの遷移先。 |
| **`on_some_succeeded`**<br>[TransitionAction](#transitionaction) | `{ finish: "failure" }` | 子ステップが **一部成功**（1 件以上成功かつ 1 件以上失敗）したときの遷移先。 |
| **`on_all_failed`**<br>[TransitionAction](#transitionaction) | `{ finish: "failure" }` | 子ステップが **すべて失敗** したときの遷移先。 |

#### 注意事項
* `execution: parallel` の `group` 内に、worktree へ書き込むワーカーを 2 つ以上入れることは禁止されています（起動前検証でエラー）。
* **入れ子時の遷移スコープと集約ルール**: `next` で遷移できるのは **同一階層の `steps` 配列内にあるステップまたは `group` の `id` のみ** です（別階層への飛び越し遷移は起動前検証でエラー）。`execution: sequential` の `group` 内では子ステップおよび入れ子の子 `group` が同階層 ID への遷移や集約分岐・`finish` を指定できます。遷移を省略した子は成功・失敗にかかわらず次の子へ進み末尾到達時に実行済みの子の最終結果で集約します（未実行の子は数えません）。子の `finish: success` は `all_succeeded`、`finish: failure` は `all_failed` として親 `group` を終了します（子ステップの実行もファイル単位の `max_steps` に計上されます）。一方、`execution: parallel` の `group` 内では並列実行のため個別の遷移は持てず、結果を親 `group` の集約へ返すのみとなります。

#### 戻り値（`${steps.<id>....}`）

| キー | 型 | 説明 |
|---|---|---|
| `status` | `文字列` | 集約ステータスに応じた結果。 |
| `aggregate` | `文字列` | `all_succeeded` / `some_succeeded` / `all_failed` |
| `children` | `マップ` | 子ステップごとの実行結果（`steps.<group_id>.children.<child_id>....`）。 |
| `errors` | `文字列` | 失敗した全子ステップのエラー出力を連結した要約。 |

---

### 7.6 `type: session`（会話のクリア・圧縮）

#### 概要
名前付きセッションの会話履歴をリセット（`clear`）または要約圧縮（`compact`）します。`when` 条件式と組み合わせることで、コンテキスト使用率や経過時間に応じた自動圧縮が行えます。

#### パラメータ

| パラメータ | 選択肢・既定値 | 説明 |
|---|---|---|
| **`session`**<br>`文字列` / **必須** | — | 操作対象の名前付きセッション（例：`implementer`）。 |
| **`action`**<br>`文字列` / **必須** | **選択肢:**<br>• `clear`<br>• `compact` | `clear`: セッション ID と `handover.md` を破棄し、次回新品セッションで起動。<br>`compact`: 現セッションに要約メモ（`handover.md`）を書き出させてセッション ID をリセットし、次回起動時に自動注入する（CLI 非依存）。 |

#### 注意事項
* 対象セッションがまだ存在しない場合（`sessions.<name>.exists == false`）は何もせず成功（またはスキップ）として扱います。
* 発動条件は共通パラメータ `when` で `sessions.<name>.*` を参照して指定します（例：`sessions.implementer.context_usage_percent >= 70 || sessions.implementer.idle_minutes >= 60`）。

#### 戻り値（`${steps.<id>....}`）

| キー | 型 | 説明 |
|---|---|---|
| `status` | `文字列` | `success` / `failure` / `skipped` |

---

### 7.7 `type: human_approval`

#### 概要
ワークフローを一時停止し、人間に判断内容とメッセージを提示して承認（`--approve`）または却下（`--reject`）を待ちます。

#### パラメータ

| パラメータ | 選択肢・既定値 | 説明 |
|---|---|---|
| **`message`**<br>`文字列` / **必須** | — | 人間に提示する承認確認メッセージ（`${...}` 変数展開に対応）。 |

#### 注意事項
* `when: "${inputs.require_human_approval}"` のように条件を付けることで、対話寄り（承認あり）と完全自動寄り（承認スキップ）を同じワークフローで切り替えられます。

#### 戻り値（`${steps.<id>....}`）

| キー | 型 | 説明 |
|---|---|---|
| `status` | `文字列` | 承認されれば `success`、却下されれば `failure`、`when` が偽なら `skipped`。 |

---

## 8. 式言語・変数・クォート規則

### 8.1 参照できる変数スコープ

| 変数 | 内容 |
|---|---|
| `inputs.<name>` | 当該ワークフロー／ステップに渡された入力パラメータ値 |
| `steps.<id>.<key>` | 実行済みステップの結果（`status`, `outputs.*`, `stdout`, `stderr`, `exit_code`, `errors`, `aggregate`, `children.*`） |
| `sessions.<name>.*` | 名前付きセッションの状態（`exists`: 真偽値、`context_usage_percent`: 使用率の近似値% または `null`、`idle_minutes`: 前回実行からの経過分数、`turns`: 累積実行回数） |
| `outputs.<field>` | 現在のステップ自身の `outputs`（`transitions` 内で省略記法として利用可） |
| `run.worktree` | 実行中 worktree の絶対パス |
| `run.state_dir` | 当該実行専用の作業ディレクトリ（`.state/runs/<run_id>`） |
| `run.control_repo` | 運用定義ディレクトリの絶対パス |
| `run.yesand` | 実行中の `yesand` バイナリの絶対パス（`command` ステップから `yesand internal ...` を呼ぶ用途） |
| `${WORKTREE}` | `sandbox` パス指定内で使える worktree の絶対パス |

### 8.2 式言語で使える演算子と組み込み関数

| 分類 | 対応要素 |
|---|---|
| **リテラル** | 数値、`true`、`false`、`null`、`'文字列'` / `"文字列"` |
| **演算子** | `!`、`&&`、`||`、`==`、`!=`、`<`、`<=`、`>`、`>=`、括弧 `(...)`、添字 `steps.a["b"]` |
| **組み込み関数** | • `contains(a, b)`: 文字列または配列 `a` に `b` が含まれるか<br>• `len(a)`: 文字列・配列・オブジェクトの長さ<br>• `startsWith(a, b)` / `endsWith(a, b)`: 前方一致 / 後方一致<br>• `coalesce(a, b, ...)`: 最初の非 `null` / 非 `undefined` 値を返す（未定義参照でもエラーにならない） |

### 8.3 `command` 内での `${...}` クォート規則
* `type: command` の `cmd` に書いた `${...}` は **自動でシェルクォート** されるため、外側に `'` や `"` を付けないでください。
* シェル自身の環境変数展開を使いたい場合は `$${VAR}`（または `$VAR`）と記述します。

---

## 9. 対象プロジェクトの解決（Orca 連携）とローカル設定（`config.local.yaml`）

### 9.1 対象プロジェクトの解決（Orca 自動取得）

* 対象となる外部 Git リポジトリは手動の登録ファイルではなく、**Orca が管理するリポジトリ一覧（`orca repo list --json`）から自動取得**します（運用定義ディレクトリ自身が Orca に登録されていても一覧には出さず、`control` を使用します）。
* `workspace.project` には予約 ID `control`（運用定義ディレクトリ自身）のほか、**Orca の `id`（UUID）→ `gitRemoteIdentity.canonicalKey` → `displayName`** の優先順で指定できます（最初に一致した種類で 1 件に決まらない場合はエラーになります）。
* 各プロジェクトの要約と鮮度メタデータは `.state/projects-index/`（Git 管理外）に保存され、`yesand projects list [--json] [--stale-only]`・`yesand projects update <project-id> (--summary <text> | --summary-file <path>) [--token <refresh-token>]` で参照・更新できます（鮮度 TTL は `config.yaml` の `projects.index_ttl_hours` で設定。要約は 64KiB 以下・空白のみ不可）。

### 9.2 マシン固有のローカル設定（`config.local.yaml`）

* **配置先**: 運用定義ディレクトリ直下の `config.local.yaml`（`.gitignore` 対象・Git 管理外）。通常ファイル（シンボリックリンク不可）かつ Git 未追跡のときのみ有効なユーザー設定として扱います。
* 運用定義ディレクトリ自身が Git リポジトリのルートである場合の、ワークフロー実行確定時の自動 Git 更新方針を保持します。初回対話時に司令塔がユーザーへ確認して自動作成します（手動編集も可）。

```yaml
git:
  auto_commit: true   # 既定: true（承認・実行確定したワークフローと依存ファイルのみコミット）
  auto_push: false    # 既定: false（既定はローカルコミットのみ、push しない）
  confirmed: true     # 初回対話時の確認が完了済みか
  # auto_push: true を承認した場合のみ以下を保存（push 前に URL 一致・単一 push URL＝fetch URL 一致・親 SHA と差分一致を検証し、確定コミットの SHA を固定して push）
  push_remote: origin
  push_branch: main
  push_urls:
    - "git@github.com:example/yesand-config.git"
```

---

## 10. 共通オブジェクト型一覧

各定義ファイル内で入れ子になって登場するオブジェクト型（構造体）の仕様一覧です。

### `AgentCandidate`
`agents/<id>.yaml` の `candidates` 配列の各要素。

| フィールド | 選択肢・既定値 | 説明 |
|---|---|---|
| **`cli`**<br>`文字列` / **必須** | **選択肢 (例):**<br>• `claude`<br>• `codex`<br>• `opencode`<br>• `pi` | 使用する AI エージェント CLI の識別子。 |
| **`model`**<br>`文字列` | 既定値: `""`（CLI 既定） | プロバイダ固有のモデル ID（例：`claude-sonnet-4-6`, `gpt-5.4`）。 |
| **`effort`**<br>`文字列` | **選択肢 (例):**<br>• `low` / `medium` / `high` / `xhigh`<br>既定値: `""`（CLI 既定） | 推論強度。対象 CLI・モデルが非対応の場合は警告ログを出して無視されます。 |
| **`network_allow_domains`**<br>`文字列の配列` | 既定値: `[]` | この候補の API 通信に必要な許可ドメイン（例：`api.anthropic.com`）。実行時にワーカー側の `sandbox.network_allow_domains` と自動マージ（和集合）されます。 |
| **`prompts`**<br>(`文字列` \| [PromptItem](#promptitem)) の配列 | 既定値: `[]` | この候補固有の補足プロンプト。実行時にワーカー側の `prompts` の末尾へ連結されます。 |

---

### `InlineAgent`
`workers/<id>.yaml` の `agent` に直接指定する単一エージェント定義。

| フィールド | 選択肢・既定値 | 説明 |
|---|---|---|
| **`cli`**<br>`文字列` / **必須** | `claude` / `codex` 等 | 使用する AI エージェント CLI の識別子。 |
| **`model`**<br>`文字列` | 既定値: `""` | 既定モデル。`workflow` / `step` 側で上書き可能。 |
| **`effort`**<br>`文字列` | 既定値: `""` | 既定 `effort`。`workflow` / `step` 側で上書き可能。 |

---

### `PromptItem`
`prompts` 配列内でファイル参照またはインライン文字列を明示するオブジェクト形式（文字列で直接ファイルパスを書く省略記法も可）。

| フィールド | 選択肢・既定値 | 説明 |
|---|---|---|
| **`file`**<br>`文字列` | `inline` と排他 | 管理リポジトリからの相対ファイルパス（例：`prompts/common.md`）。 |
| **`inline`**<br>`文字列` | `file` と排他 | プロンプトとしてそのまま連結する文字列。 |

---

### `WorkerSandbox`
`workers/<id>.yaml` の `sandbox` に指定する `nono` サンドボックス設定。

| フィールド | 選択肢・既定値 | 説明 |
|---|---|---|
| **`read_allow`**<br>`文字列の配列` | 既定値: `[]` | 読み取りを許可するパス一覧。`${WORKTREE}` や `${GOPATH}` 等の変数展開に対応。 |
| **`write_allow`**<br>`文字列の配列` | 既定値: `[]` | 書き込みを許可するパス一覧。読み取り専用ワーカーは `[]` を指定します。 |
| **`network_allow_domains`**<br>`文字列の配列` | 既定値: `[]` | 通信を許可するドメイン一覧。未指定・空配列の場合は外部通信を完全遮断します。`agents/` 参照時は選択候補のドメインと自動マージされます。 |
| **`secrets_proxy`**<br>`真偽値` | 既定値: `false` | `true` の場合、`nono` のファントムトークンによる秘密鍵プロキシ隠蔽を有効にします。 |
| **`nono_extends`**<br>`文字列の配列` | 既定値: `[]` | 継承する `nono` プロファイル名。権限を広げる場合があるため内容を確認して使用してください。 |
| **`env`**<br>`マップ<変数名, 文字列>` | 既定値: `{}` | サンドボックス内ワーカーへ渡す環境変数。値にはパスと同じ `${変数}` が使えます（例：`GOCACHE` を実行専用ディレクトリに向ける）。 |

---

### `CommandPolicy`
`workers/<id>.yaml` の `command_policy` に指定するコマンド制限設定（`PATH` ラッパーによる誤操作防止のソフトガード。`git push` 等の実効防御は `sandbox.network_allow_domains` と認証非渡しで担保されます）。

| フィールド | 選択肢・既定値 | 説明 |
|---|---|---|
| **`deny_commands`**<br>`文字列の配列` | 既定値: `[]` | `PATH` ラッパー（shim）で誤操作を防止するコマンドまたはサブコマンド（例：`git push`, `git reset --hard`, `rm -rf`）。 |

---

### `OutputFieldSpec`
`workers/<id>.yaml` の `outputs.<フィールド名>` に指定する構造化戻り値の型定義。

| フィールド | 選択肢・既定値 | 説明 |
|---|---|---|
| **`type`**<br>`文字列` / **必須** | **選択肢:**<br>• `boolean`<br>• `number`<br>• `integer`<br>• `string`<br>• `array`<br>• `object` | 戻り値フィールドの型。ワーカー完了時に `output.json` に対してスキーマ検証されます。 |
| **`description`**<br>`文字列` | — | フィールドの意味（ワーカーへのプロンプト指示にも利用されます）。 |
| **`required`**<br>`真偽値` | 既定値: `true` | `true` の場合、このフィールドが欠落していると検証エラーになります。 |

---

### `SessionSpec`
`workflows/<id>.yaml` の `sessions.<セッション名>` に指定するセッションの実体定義。

| フィールド | 選択肢・既定値 | 説明 |
|---|---|---|
| **`worker`**<br>`文字列` / **必須** | — | 使用するワーカー ID（`workers/<id>.yaml` の `<id>`）。 |
| **`model`**<br>`文字列` | 既定値: `""` | このセッション限定で上書きするモデル ID（最優先）。`agents/` フォールバック時は第 1 候補にのみ適用され、2 番目以降の候補は同一 CLI でも候補自身のモデルを使用します。 |
| **`effort`**<br>`文字列` | 既定値: `""` | このセッション限定で上書きする `effort`（最優先）。フォールバック時の扱いは `model` と同じ。非対応 CLI / モデル時は警告して無視。 |
| **`max_retries`**<br>`整数` | — | このセッションに対して許可する差し戻し上限回数。上限超過時は強制的に失敗終了します。 |

---

### `WorkspaceSpec`
`workflows/<id>.yaml` の `workspace` に指定する worktree 準備設定。

| フィールド | 選択肢・既定値 | 説明 |
|---|---|---|
| **`project`**<br>`文字列` | — | Orca が管理するリポジトリの `displayName`・`canonicalKey`・`id`（`${inputs.project}` 等の式も可）。予約 ID `control` は運用定義ディレクトリ自身を指します。 |
| **`name`**<br>`文字列` | 自動生成（実行 ID 由来） | 作成する worktree の名前。 |
| **`base_branch`**<br>`文字列` | リポジトリの `origin/HEAD`（取得不可時は現在ブランチまたは `main`） | worktree を切る起点ブランチ。 |

---

### `InputSpec`
`workflows/`・`steps/` の `inputs.<パラメータ名>` に指定する入力パラメータ定義。

| フィールド | 選択肢・既定値 | 説明 |
|---|---|---|
| **`type`**<br>`文字列` | **選択肢:**<br>• `string`<br>• `boolean`<br>• `number`<br>既定値: `string` | 入力値の型。 |
| **`required`**<br>`真偽値` | 既定値: `false` | `true` の場合、未指定（かつ `default` なし）だと起動前エラーになります。 |
| **`default`**<br>`任意` | — | 未指定時に使われる既定値。 |
| **`description`**<br>`文字列` | — | パラメータの説明（対話時にユーザーへ提示されます）。 |

---

### `CommandSandbox`
`type: command` の `sandbox` に詳細設定を渡すオブジェクト型。

| フィールド | 選択肢・既定値 | 説明 |
|---|---|---|
| **`read_allow`**<br>`文字列の配列` | 既定値: `[]` | サンドボックス内で追加許可する読み取りパス。 |
| **`write_allow`**<br>`文字列の配列` | 既定値: `[]` | サンドボックス内で追加許可する書き込みパス。 |
| **`network_allow_domains`**<br>`文字列の配列` | 既定値: `[]` | サンドボックス内で許可する通信ドメイン。 |
| **`nono_extends`**<br>`文字列の配列` | 既定値: `[]` | 継承する `nono` プロファイル名。 |

---

### `TransitionAction`
`on_success`・`on_failure`・`on_all_succeeded` 等に指定する遷移先。

| フィールド | 選択肢・既定値 | 説明 |
|---|---|---|
| **`next`**<br>`文字列` | `finish` と排他 | 次に遷移する**同一階層の `steps` 配列内**のステップまたは `group` の `id`（前段への差し戻しも可。別階層への飛び越し遷移は不可）。 |
| **`finish`**<br>`文字列` | **選択肢:**<br>• `success`<br>• `failure`<br>`next` と排他 | 当該ワークフロー／ステップを終了し、成功または失敗を確定します。 |

---

### `ConditionalTransition`
ステップの `transitions` 配列の各要素。`TransitionAction` の `next` / `finish` に加えて分岐条件を持ちます。

| フィールド | 選択肢・既定値 | 説明 |
|---|---|---|
| **`when`**<br>`文字列` | `default` と排他 | 条件式（例：`outputs.no_duplicate_logic == true`）。真のときこの遷移を採用します。 |
| **`default`**<br>`null`（キー有無で判定） | `when` と排他 | いずれの `when` にも一致しなかった場合のフォールバック遷移（YAML では `- default:` と記述）。 |
| **`next`**<br>`文字列` | `finish` と排他 | 遷移先ステップ `id`。 |
| **`finish`**<br>`文字列` | `success` / `failure`（`next` と排他） | ワークフロー／ステップの終了状態。 |
