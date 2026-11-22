# 02. ロール設計・権限境界・ガード仕様書

## 1. ロール定義一覧

本システムでは、役割ごとに責任範囲・起動形態・許可モデルを厳格に分離します。

| ロール | 常駐 | Orca 上の位置づけ | 主な責務 | 禁止事項 |
|---|---|---|---|---|
| **Secretary**（窓口） | Yes（メインセッション） | Coordinator (`Run` 所有者) | ユーザー対話、2レーン判定、タスク分解、ワーカー派遣、判断エスカレーション仲介、PR作成/マージ実行（人間承認後）、レトロスペクティブ | 原則としてコード編集・ビルド・テスト等の実作業を自ら行わない（軽量レーン例外を除く） |
| **Worker**（作業者） | No（タスク単位） | Dispatched Worker (`new-child` / `new-top-level` worktree) | 指定されたスコープ内での実装、調査、テスト、コミット、学びの `raw/` 記録 | スコープ外ファイル変更、他ワーカー作業領域への干渉、`git push` / `pr create` / 破壊的 Git 操作 |
| **Reviewer**（独立検証） | No（検証時のみ） | Dispatched Worker（別モデル推奨: `codex` 等） | Worker の差分・設計に対する敵対的レビュー、Blocker/Major の検出 | 対象リポジトリのコードを直接書き換えること（読み取り専用レビューに徹する） |
| **Curator**（知見整理） | No（閾値超過時） | Dispatched Worker（オンデマンド） | `.org/knowledge/raw/` の整理・`curated/` への統合、スキル/ルール改善案の起案 | アプリケーションコードの編集、ユーザー承認なしでのスキル/ルール本番反映 |

---

## 2. タスクルーティング: 2レーン制

Secretary はユーザーから依頼を受けた際、まず以下の基準で実行レーンを判定します。

```mermaid
flowchart TD
    Start["ユーザーからの作業依頼"] --> Check1{"推定工数 S 以下<br/>かつ 単一ファイル級？"}
    Check1 -->|No| Heavy["重量レーン<br/>(Orca Worker 派遣)"]
    Check1 -->|Yes| Check2{"判断境界・エスカレーション<br/>の想定なし？"}
    Check2 -->|No| Heavy
    Check2 -->|Yes| Check3{"日またぎ・長時間監視<br/>の必要なし？"}
    Check3 -->|No| Heavy
    Check3 -->|Yes| Light["軽量レーン<br/>(自セッション内サブエージェント直処理)"]

    Light --> LightRule["条件: 独立作業ディレクトリ / push・PRは人間ゲート維持"]
    Heavy --> HeavyRule["条件: タスク分解 → worktree隔離 → Worker派遣 → 独立レビュー"]
```

- **原則**: 迷ったら**重量レーン**に倒す。
- **1 worker = 1 task = 1 scope**: 重量レーンで派遣済みの Worker に対し、元タスクのスコープ外の別件を追送してはならない。別件は必ず新しい Task / Worker として起案する。

---

## 3. 多層防御と Orca Plugin Hook 仕様

`claude-org-ja` では `settings.local.json` と Claude Code の `PreToolUse` フックでガードを実現していました。本システムではこれに加え、**Orca プラグインの `contributes.hooks` を第1防御線**として導入し、使用エージェント（Claude / Codex 等）に依存しない統一的な強制力を確保します。

### 3.1 Hook による遮断ルール一覧

プラグインの `orca-plugin.json` では、すべてのガード Hook に `"onError": "deny"` を設定し、**プラグイン障害時は安全側（拒否: fail-closed）に倒す**設計とします。

| Orca Hook イベント | 対象 | 検証ロジックと遮断条件（`{ deny: reason }`） |
|---|---|---|
| `workspace.create.before` | 全ワークスペース作成 | 1. 同時稼働ワーカー数が `org-config.json` の上限（既定 `5`）を超過している場合は警告/拒否。<br>2. タスク ID の重複予約を拒否。 |
| `agent.launch.before` | エージェント起動 | 1. 登録済みロール（`secretary` / `worker` / `reviewer` / `curator`）以外の不正な起動パラメータを検証。<br>2. 無制限バイパスフラグ（`--dangerously-skip-permissions` 等）の不正注入を検知・遮断（ポリシー許可設定時を除く）。 |
| `agent.prompt.before` | プロンプト送信 | 1. Worker が `raw/` やスコープ外パスへの書き込みを誘導する不正な事前許可文言を含まないか検査。<br>2. プロンプトに Task ID / スコープ境界メタデータが付与されているか検証。 |
| `agent.tool.before` | ツール実行直前（全エージェント共通） | 以下の「絶対禁止コマンド・パス保護」に一致した場合、`{ deny: reason }` を返却して即座にブロックする（詳細下記）。 |
| `terminal.send` | ターミナルへのテキスト送信 | 1. ワーカーのターミナルに対する危険なシェルコマンド直接注入を検査。<br>2. `git push --force` 等の破壊的コマンドをブロック。 |
| `agent.tool.after` | ツール実行直後 | 1. 監査ログ（`.org/state.db` の `events` テーブル）へのツール実行記録。<br>2. `.org/knowledge/raw/` への新規ファイル作成を検知し、キュレーション閾値チェックをトリガー。 |

### 3.2 `agent.tool.before` 絶対禁止ルール（Fail-Closed）

Worker / Reviewer / Curator が実行しようとしたツール呼び出し（ファイル編集・Bash コマンド）に対し、Plugin Worker は以下のルールで評価を行います。

```mermaid
flowchart TD
    ToolCall["agent.tool.before イベント受信"] --> RoleCheck{"呼び出し元のロール判定<br/>(sessionId / workspaceId から特定)"}

    RoleCheck -->|Secretary| SecGuard{"危険操作チェック<br/>(force-push / --no-verify 等)"}
    SecGuard -->|該当| Deny["{ deny: 理由 }"]
    SecGuard -->|非該当| Allow["next(event) で許可"]

    RoleCheck -->|Worker| WGuard1{"破壊的 Git 操作？<br/>git push / reset --hard /<br/>branch -D / --no-verify"}
    WGuard1 -->|Yes| Deny
    WGuard1 -->|No| WGuard2{"機密・保護パスへのアクセス？<br/>.env / ~/.ssh / .org/state.db /<br/>.org/registry/"}
    WGuard2 -->|Yes| Deny
    WGuard2 -->|No| WGuard3{"割り当て worktree 外への<br/>ファイル書き込み？<br/>(knowledge/raw/ は例外許可)"}
    WGuard3 -->|Yes| Deny
    WGuard3 -->|No| Allow

    RoleCheck -->|Reviewer / Curator| RGuard{"許可された書き込み先か？<br/>(Reviewer: 書込全面禁止 /<br/>Curator: knowledge/ のみ)"}
    RGuard -->|No| Deny
    RGuard -->|Yes| Allow
```

#### 具体的な遮断パターンリスト

1. **Git 破壊的操作・承認バイパス（全ロール対象、ただし通常の `git push` は Secretary の人間承認後のみ許可）**:
   - `git push --force`, `git push -f`, `git push --force-with-lease`（許可リスト外）
   - `git reset --hard`
   - `git branch -D`
   - `--no-verify`（commit / push フックのバイパス）
   - Worker / Reviewer / Curator による `git push` および `gh pr create` / `gh pr merge`（PR 操作は人間ゲートを経た Secretary のみ）
2. **保護対象パスへのアクセス**:
   - `.org/state.db` への直接 SQLite 書き込み（Plugin Worker 経由の正規 API のみ許可）
   - `.org/registry/` の Worker による改変
   - 秘密情報パターン（`.env`, `.env.*`, `~/.ssh/*`, `*.pem`, `credentials.json` 等）の読み書き
   - 他ワーカーの worktree パスへの読み書き（`1 worker = 1 workspace` 境界の強制）
3. **ディレクトリ再帰削除**:
   - ワークスペースルートや `.org/` を対象とした `rm -rf`

---

## 4. 人間ゲート（Human Gates）の定義

以下の 5 つのタイミングでは、AI エージェントは自律進行を**必ず停止**し、Orca の Decision Gate（`orca orchestration gate-create`）または対話プロンプトを通じて人間の明示的承認を待ちます。また、プラグインのステータスバーおよび通知機能（`notifications.show`）で人間に知らせます。

| Gate ID | 発火タイミング | 提示内容 | 人間のアクション |
|---|---|---|---|
| `gate_task_plan` | 複雑な依頼を複数タスクに分解した直後（任意・大規模時） | タスク DAG、並列数、使用モデル | 承認 / 修正指示 / キャンセル |
| `gate_escalation` | Worker から `ask`（設計判断・仕様曖昧・スコープ拡張）が来た時 | 質問内容、選択肢（推奨案付き）、影響範囲 | 選択肢の回答 / 指示入力 |
| `gate_review_ready` | Worker 完了 + Reviewer 通過後（`review` 状態遷移時） | 変更サマリー、テスト結果、レビュー結果 | PR 作成・Push 承認 / 修正差し戻し |
| `gate_merge_approval` | PR 作成後、CI がすべて Green になった時 | PR URL、CI 結果、差分概要 | マージ承認 / 保留 |
| `gate_knowledge_promote` | Curator がスキル・ルールの新規作成/更新を提案した時 | 根拠となった知見、変更案の差分 | 反映承認 / 却下 |
