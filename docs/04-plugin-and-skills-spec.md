# 04. Orca プラグイン・スキル・UI パネル実装仕様書

## 1. Orca プラグインマニフェスト (`orca-plugin.json`)

本プラグインは `trusted-worker` プロファイルを使用し、Orca `>=1.4.248`（`contributes.hooks` および `ui: "components"` 対応バージョン）をターゲットとします。

```json
{
  "$schema": "https://orca.dev/schemas/orca-plugin.v2.json",
  "manifestVersion": 2,
  "execution": "trusted-worker",
  "id": "agent-org",
  "name": "Agent Org (Multi-Agent Collaboration)",
  "version": "0.1.0",
  "description": "ロール境界・Hookガード・人間ゲート・ナレッジ自己成長を備えたマルチエージェント開発コックピット",
  "license": "MIT",
  "engines": {
    "orca": ">=1.4.248"
  },
  "pluginApi": 1,
  "main": "./src/worker.ts",
  "capabilities": [
    "workspace:read",
    "workspace:write",
    "workspace:create",
    "agent:read",
    "agent:launch",
    "terminal:read",
    "terminal:send",
    "notifications:show",
    "storage:own",
    "settings:own"
  ],
  "contributes": {
    "panels": [
      {
        "id": "cockpit",
        "title": "Agent Org Cockpit",
        "entry": "./src/panel.tsx",
        "ui": "components",
        "icon": "bot"
      }
    ],
    "statusBarItems": [
      {
        "id": "org-status",
        "text": "Org: IDLE",
        "icon": "bot",
        "tone": "neutral",
        "tooltip": "Agent Org セッション状態と承認待ち件数"
      }
    ],
    "commands": [
      {
        "id": "agent-org.openCockpit",
        "title": "Agent Org: コックピットを開く",
        "when": "global"
      },
      {
        "id": "agent-org.refreshState",
        "title": "Agent Org: 状態を強制同期",
        "when": "workspace"
      }
    ],
    "events": [
      { "on": "workspace.created" },
      { "on": "workspace.removed" },
      { "on": "agent.status.changed" },
      { "on": "workspace.changed" }
    ],
    "hooks": [
      { "event": "workspace.create.before", "onError": "deny" },
      { "event": "agent.launch.before", "onError": "deny" },
      { "event": "agent.prompt.before", "onError": "deny" },
      { "event": "agent.tool.before", "onError": "deny" },
      { "event": "agent.tool.after", "onError": "pass" },
      { "event": "terminal.send", "onError": "deny" }
    ],
    "settings": [
      {
        "key": "maxConcurrentWorkers",
        "type": "number",
        "title": "最大同時ワーカー数",
        "default": 5
      },
      {
        "key": "curateThreshold",
        "type": "number",
        "title": "キュレーション自動推奨の raw 知見閾値",
        "default": 5
      },
      {
        "key": "defaultWorkerAgent",
        "type": "string",
        "title": "既定の実装ワーカーエージェント",
        "default": "claude"
      },
      {
        "key": "defaultReviewerAgent",
        "type": "string",
        "title": "既定の独立レビューエージェント",
        "default": "codex"
      }
    ]
  }
}
```

> [!NOTE]
> `engines.orca` が `>=1.4.248` のため `publisher` フィールドは省略します（Orca がローカル開発時は `local`、GitHub 配布時はリポジトリオーナーから自動導出します）。また、`orca-` プレフィックスは公式予約のため `id` は `agent-org` とします。

---

## 2. Plugin Worker 実装仕様 (`src/worker.ts`)

`activate(orca: OrcaWorkerApi)` で以下を登録します。

### 2.1 RPC ハンドラ (`orca.panels.handle`)
サイドバーパネルおよび CLI (`orca plugin dev request`) から呼び出されるハンドラ群です。

| ハンドラ名 | 引数 | 動作・戻り値 |
|---|---|---|
| `getState` | `{}` | `.org/state.db` と `.org/knowledge/` を集計し、`CockpitStateSnapshot` を返す |
| `resolveGate` | `{ gateId: string, resolution: string, action: 'approve' \| 'cancel' }` | `gates` テーブルを更新し、`orca.host.call('terminal.sendText', ...)` または通知経由で Secretary へ結果を伝達する |
| `suspendSession` | `{ resumeInstructions?: string }` | `org_sessions` を `SUSPENDED` に更新し、スナップショットを生成 |
| `resumeSession` | `{}` | `org_sessions` を `ACTIVE` に更新し、前回の `activeRuns` と `resumeInstructions` を返す |
| `recordRunTransition` | `{ taskId: string, toStatus: WorkRunStatus, note?: string, prUrl?: string }` | `StateWriter` 経由で `runs.status` を遷移させ、`.org/org-state.md` を再生成 |

### 2.2 イベントリスナー (`orca.events.on`)
- **`agent.status.changed`**:
  - `state === 'done'` かつ `mainAgent?.outcome === 'failure'` の場合、`events` に記録し `notifications.show` で警告を出す。
  - ステータスバー (`statusBar.update`) の稼働数・`tone`（承認待ちがあれば `warning`）を更新する。
- **`workspace.removed`**:
  - 該当 `workspaceId` に紐づく `runs` が `Terminal` 状態でない場合、`events` に異常終了の記録を残す。

### 2.3 Hook ハンドラ (`orca.hooks.on`)
- [02-roles-and-permissions.md](./02-roles-and-permissions.md) §3.1・§3.2 のルールに従い、`guard.ts` モジュールで純粋関数として評価し、違反時は `{ deny: "[agent-org] <具体的な拒否理由>" }` を返す。

---

## 3. サイドバーコックピット UI 仕様 (`src/panel.tsx`)

`ui: "components"` モード（React hooks / DOM 不可、`orca` の `atom` とコンポーネントプリミティブを使用）で実装します。

### 画面構成（上から順にセクション配置）

1. **ヘッダー & セッション状態バー**:
   - セッション状態バッジ（`IDLE` / `ACTIVE` / `SUSPENDED`）
   - 現在の目的 (`currentObjective`)
   - 操作ボタン（`状態更新`）
2. **承認待ちゲート（Pending Human Gates）** *(1件以上ある場合のみ最優先表示)*:
   - Gate 種別バッジ（`判断仰ぎ` / `PR承認` / `マージ承認` / `ナレッジ昇格`）
   - 対象タスク ID と質問本文
   - 選択肢ボタン群（ワンクリックで `resolveGate` RPC を呼び出し）
3. **稼働中タスク一覧（Active Runs）**:
   - 各タスクの `taskId`, `title`, `role`, `agentKind`, `status` バッジ、`branchName`
   - PR URL がある場合はリンク表示
   - 経過時間表示には `<RelativeTime at={ms} />` を使用（ポーリング禁止）
4. **ナレッジ & 自己成長ステータス**:
   - `raw/` 蓄積数 vs 閾値（例: `3 / 5 件`）と `curated/` 総数

---

## 4. スキル群仕様（`.claude/skills/org-*/SKILL.md`）

プログレッシブ・ディスクロージャー原則に基づき、ルート指示ファイル（`CLAUDE.md` / `AGENTS.md`）は最小限にとどめ、手順は以下のスキルに分離します。

| スキル名 | トリガー条件 | 主な実行内容 |
|---|---|---|
| `org-start` | ユーザーが組織運用を開始する時 | 1. `.org/registry/projects.md` 確認・生成<br>2. `.org/org-state.md` から前回状態確認<br>3. `orca orchestration run-create --environment local` で Run 作成 |
| `org-delegate` | 実作業が発生する依頼を受けた時 | 1. 2レーン判定（軽量なら自セッションサブエージェント、重量なら継続）<br>2. タスク分解 & `task-create`（依存関係 `--deps` 指定）<br>3. `worker-start --worktree new-child --agent claude --spec-file ...` 実行<br>4. ターン終了し、Orca による起床を待つ |
| `org-escalation` | Worker から `ask` が届いた時 | 1. Secretary で回答可能なら即座に `orca orchestration reply`<br>2. 人間判断が必要なら `gate-create` を発行し、選択肢付きで人間に提示して停止 |
| `org-pull-request` | Worker が `worker_done` を返した時 | 1. `worker-start --agent codex` で独立レビューを実行<br>2. Blocker/Major ゼロまで Worker へ差し戻しループ<br>3. 通過後、人間に PR 作成・Push 承認を要求（`gate_review_ready`）<br>4. 承認後に `git push` & `gh pr create`、CI 監視後にマージ承認要求（`gate_merge_approval`）<br>5. マージ後に `worktree` 片付けと `completed` 遷移 |
| `org-retro` | タスク完了・クローズ時 | 1. 委譲プロセスの振り返り<br>2. `raw/` 件数が閾値以上なら `/org-curate` 用ワーカーをオンデマンド起動 |
| `org-curate` | Curator ワーカー起動時 | 1. `.org/knowledge/raw/` の読み込み・統合・`.org/knowledge/curated/` への整理<br>2. 同種パターン 3件以上でスキル/ルール改善案を起案し Secretary へ報告 |
| `org-suspend` | 「今日は終わり」「中断して」時 | 1. 稼働中ワーカーの現在地を `.org/org-state.md` に記録<br>2. 次回再開メモ（`resumeInstructions`）を保存し `SUSPENDED` へ遷移 |
| `org-resume` | 中断状態からの再開時 | 1. `.org/org-state.md` と `orca orchestration run-list / task-list` を突合<br>2. ユーザーに再開サマリーを提示 |

---

## 5. `orca orchestration` CLI 連携規約

Secretary およびスクリプトが Orca CLI を呼び出す際は、以下の規約を厳守します。

1. **必ず `--json` と `--environment local` を付与**する（ローカル Orca ランタイムへの確実な接続と機械可読出力のため）。
2. **長文スペックはファイル経由で渡す**: シェルのヒアドキュメント（`<<` / `<<<`）はハングの原因になるため禁止。一時ファイルに書き出して `--spec-file <path>` または `--body-file <path>` を使用する。
3. **ポーリング禁止**: `worker-start` や `reply` を実行した後は、監視ループや `sleep` を回さず、**必ずターンを終了する**。Orca が `ask` や `worker_done` 到着時に Secretary を自動的に起床させる。
4. **出力確認**: ワーカーのターミナル出力を読む場合は `orca orchestration worker-read --source auto --json` を使用する。
