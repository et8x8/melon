# Orca マルチエージェント協調開発システム 設計書・仕様書

本ドキュメント群は、[suisya-systems/claude-org-ja](https://github.com/suisya-systems/claude-org-ja) の**マルチエージェント運用規律フレームワーク**を参考に、**Orca (`orca.dev`)** 上で複数のAIエージェントが安全かつ自律的に連携して開発を行うための機能（仮称: **Agent Org** / プラグインID: `agent-org`）の設計書・実装仕様書です。

> [!IMPORTANT]
> 本ドキュメント群は**設計レビュー用**です。人間のレビュー・承認が完了するまで、実装コード（プラグイン本体、スクリプト、スキル実体）の生成は行いません。
> レビュー承認後は、本 `docs/` 配下のドキュメント群をそのまま実装担当の AI エージェントに渡すことで、設計に沿った実装を開始できる粒度で記述しています。

---

## 1. ドキュメント構成と読む順番

| # | ファイル | 主な内容 | 対象読者 |
|---|---|---|---|
| 0 | [README.md](./README.md) | 全体概要・設計方針・`claude-org-ja` との対応表（本ファイル） | 人間 / AI |
| 1 | [01-architecture.md](./01-architecture.md) | 4層アーキテクチャ・Orca ネイティブ機能との統合・処理シーケンス図 | 人間 / AI |
| 2 | [02-roles-and-permissions.md](./02-roles-and-permissions.md) | ロール定義・2レーン判定・権限境界・Hook による多層防御 | 人間 / AI |
| 3 | [03-state-machine-and-schema.md](./03-state-machine-and-schema.md) | 状態遷移図（Mermaid）・SQLite スキーマ・SoT（Single Source of Truth）規約 | 人間 / AI |
| 4 | [04-plugin-and-skills-spec.md](./04-plugin-and-skills-spec.md) | `orca-plugin.json`・Worker/Panel 実装仕様・スキル（`SKILL.md`）仕様・CLI連携 | AI / 人間 |
| 5 | [05-implementation-plan-and-testing.md](./05-implementation-plan-and-testing.md) | フェーズ別実装計画・ディレクトリ構成・テスト/検証手順・受け入れ基準 | AI / 人間 |

---

## 2. 背景と設計思想

### 2.1 `claude-org-ja` から継承する中核価値

`claude-org-ja` が実現している以下の運用規律を、Orca の環境でもそのまま（かつよりネイティブに）再現します。

1. **窓口一元化（Secretary First）**: 人間は1つの窓口（Secretary）と対話するだけでよく、タスク分解・ワークツリー準備・ワーカー派遣・状態追跡・振り返りは裏で自動的に進む。
2. **人は判断に集中**: タスクの選択、`git push`・PR作成・マージ、重要な設計判断・スコープ変更などの「人間ゲート（Human Gate）」でのみ人間を呼び出す。
3. **明示的な権限境界と多層防御**: ワーカーに無制限の権限（`bypassPermissions` 等）をばら撒かず、タスク単位のワークスペース分離（`1 worker = 1 task = 1 scope`）と Hook による事前遮断（fail-closed）を組み合わせる。
4. **品質重視の少数並列（3〜5ワーカー）と独立レビュー**: 大量並列（20+）で破綻させるのではなく、少数精鋭の並列実行と、別モデル（例: `claude` 実装 → `codex` レビュー）による独立レビューゲートを組み込む。
5. **中断・再開と自己成長ループ**: セッションをまたいだ状態復元と、作業から得た生の学び（`knowledge/raw/`）を整理（`knowledge/curated/`）してスキルやルールへ昇華するループを持つ。

### 2.2 Orca (`orca.dev`) 向けに最適化するポイント

`claude-org-ja` は Claude Code 単体 + `tmux` / `renga` + MCP (`org-broker` / `renga-peers`) を前提として自前のインフラ層を構築していました。一方、**Orca は以下の機能をランタイム標準で備えています**:

| `claude-org-ja` の構成要素 | Orca での対応・置換先 | 設計上のメリット |
|---|---|---|
| `renga` / `tmux` / WezTerm（端末多重化・ペイン制御） | **Orca Worktree & Terminal (`orca worktree`, `orca terminal`)** | 疑似端末やペイン分割の自前実装が不要。GUI 上でワークスペース・ターミナルを統合管理できる |
| `renga-peers` / `org-broker` MCP（エージェント間通信） | **Orca Orchestration (`orca orchestration run-create/task-create/worker-start/send/ask/reply/gate-*`)** | タスク DAG・リアクティブ起床（ポーリング不要）・エスカレーション・決定ゲートが標準装備 |
| **Dispatcher**（常駐ペイン起動代行インスタンス） | **廃止（Orca Orchestration + Plugin Worker に統合）** | `claude-org-ja` で Dispatcher が必要だった主因（プロンプト承認の画面打鍵・非同期起動待ち）が Orca の `worker-start` で不要になるため、構成がシンプルになりコンテキスト消費も減る |
| Claude Code Hooks (`PreToolUse` 等) | **Orca Plugin Hooks (`contributes.hooks`: `agent.tool.before`, `agent.prompt.before`, `agent.launch.before`, `workspace.create.before`, `terminal.send`)** | Claude 専用ではなく、Orca が管理する全エージェント（Claude / Codex 等）に対して統一的にガードを適用可能 |
| `dashboard/server.py` (Python HTTP + SSE) | **Orca Plugin Sidebar Panel (`ui: "components"`) + StatusBar Item** | 別ポートのローカルサーバーを立てずに、Orca サイドバー内にネイティブ UI のコックピットを常駐表示できる |
| Claude Code 単一プロバイダ制約 | **Orca マルチエージェント対応 (`--agent claude \| codex \| ...`)** | 実装ワーカーは Claude、独立レビューワーカーは Codex といった使い分けが `worker-start --agent` 1つで完結する |

---

## 3. 意図的に持たない機能（Non-Goals）

`claude-org-ja` の設計哲学（`docs/non-goals.md`）を踏襲し、以下は本システムのスコープ外とします。

1. **全ワーカーへの無制限権限付与**: 全自動バイパスを既定にしない。必ずタスク単位ワークツリーと Hook ガードを通す。
2. **固定の職能ロールプール**: 「フロントエンド担当」「QA担当」などの固定常駐エージェントは持たず、タスクごとに必要な文脈を載せたワーカーを都度起動・解放する。
3. **20+ の大規模並列実行**: ピーク 3〜5 ワーカーを推奨上限とし、人間がレビュー・判断を追える品質を保つ。
4. **独自の PTY / 端末多重化層の実装**: 端末・チャット・ワークスペース管理はすべて Orca 本体へ委譲する。
5. **外部公開 HTTP API**: プラグイン・状態ストア・通信はすべてローカルの Orca ランタイム内に閉じる。

---

## 4. 実装対象コンポーネントの全体像

実装フェーズでは、以下の 2 つの成果物群を構築します。

1. **Orca プラグイン (`agent-org`)**:
   - Orca のイベント購読・Hook によるガード強制・SQLite 状態管理・サイドバーコックピット UI・ステータスバー表示を担当。
   - ※ Orca の仕様上、`orca-` で始まるプラグイン ID は公式カタログ用に予約されているため、ID は `agent-org` 等とします。
2. **運用スキル & ルール群 (`.claude/skills/` / Orca Skills)**:
   - Secretary / Worker / Reviewer / Curator の行動規範と、プログレッシブ・ディスクロージャーに基づく段階的ワークフロー（`/org-start`, `/org-delegate`, `/org-escalation`, `/org-pull-request`, `/org-retro`, `/org-curate`, `/org-suspend`, `/org-resume` 等）を提供。
