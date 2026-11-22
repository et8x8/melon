# 03. 状態遷移・データモデル・永続化仕様書

## 1. Single Source of Truth (SoT) 原則

`claude-org-ja` の M4 アーキテクチャ（`state.db` 正本化）を踏襲し、状態表面を **Authoritative（正本）** と **Derived（派生）** に厳格に分離します。

| 層 | パス / 保存先 | 種別 | 役割 | 書き込み主体 |
|---|---|---|---|---|
| **SQLite DB** | `.org/state.db` | **Authoritative** | `org_sessions`, `runs`, `tasks`, `dispatches`, `gates`, `events` の唯一の正本 | `agent-org` Plugin Worker (`StateWriter`) のみ |
| **Orca ランタイム状態** | Orca 内部ストア (`orca orchestration`) | **Authoritative (実行系)** | ライブなターミナル/チャット/メールボックス/DAG 実行状態 | `orca` CLI / Plugin Worker がイベント同期 |
| **Markdown スナップショット** | `.org/org-state.md` | **Derived** | 人間および `/org-resume` 時にエージェントが読む状態サマリー | `StateWriter` のコミット後フックで自動生成（直接編集禁止） |
| **JSON 投影** | `.org/org-state.json` | **Derived** | 外部スクリプト・CI 向けの構造化スナップショット | `StateWriter` のコミット後フックで自動生成 |

---

## 2. 状態遷移図（Mermaid）

### 2.1 組織セッション状態遷移 (`org_sessions.status`)

```mermaid
stateDiagram-v2
    [*] --> IDLE: 初回セットアップ完了 (/org-setup)
    IDLE --> ACTIVE: /org-start 実行 (セッション開始)
    ACTIVE --> SUSPENDED: /org-suspend 実行 (状態保存・中断)
    SUSPENDED --> ACTIVE: /org-resume 実行 (状態復元・再開)
    ACTIVE --> IDLE: 全Run完了 & 組織停止
    SUSPENDED --> IDLE: セッションリセット
```

> **不変条件 (Invariant)**:
> `ACTIVE → SUSPENDED` の遷移は組織全体のセッション状態のみを変更し、個別の `runs.status`（`in_use` や `review`）は変更しない。これにより再開時に各タスクの正確な途中状態を復元できる。

### 2.2 ワークラン状態遷移 (`runs.status`)

`runs.status` は以下の **閉じた 7 値** のみを許容します（SQL `CHECK` 制約で強制）。

`queued | in_use | review | completed | failed | suspended | abandoned`

```mermaid
stateDiagram-v2
    [*] --> queued: T1 予約作成 (Secretary がタスク分解・枠確保)

    queued --> in_use: T2 Worker 起動完了 (worker-start 成功 / agent.status=working)
    queued --> abandoned: T8 起動失敗・並列上限超過・キャンセル

    in_use --> in_use: T3 進捗更新 / 質問応答 (ask → reply)
    in_use --> review: T4 Worker 完了報告 & 独立レビュー通過 (worker_done)
    in_use --> failed: T9 回復不能エラー / テスト・レビュー致命的失敗確定
    in_use --> abandoned: T7 プロセス異常終了 (exited/lost) かつ再派遣を人間が辞退
    in_use --> suspended: 長期中断 (明示的なタスク一時退避)

    suspended --> in_use: タスク再開 (worker-start / resume)
    suspended --> abandoned: 中断のまま破棄

    review --> in_use: T6 レビュー差し戻し・人間からの追加修正指示
    review --> completed: T5 クローズ条件達成 (PRマージ完了 / 人間承認クローズ)
    review --> abandoned: PRクローズ・作業破棄

    completed --> [*]
    failed --> [*]
    abandoned --> [*]
```

#### 概念グループ（クエリ述語）の定義

実装上のバグ（「予約中」と「実行中」の混同）を防ぐため、以下の 4 つの述語を固定します。

| 概念 | SQL 述語 (`runs.status IN ...`) | 用途 |
|---|---|---|
| **Active Reservation（枠占有）** | `('queued', 'in_use', 'review')` | 新規タスクの並列上限チェック・worktree 競合判定に使用 |
| **Active Execution（実行中）** | `('in_use')` | 現在ライブな Worker が稼働中かどうかの判定に使用 |
| **User-Visible（コックピット表示）** | `('in_use', 'review', 'queued')` | サイドバー UI・`org-state.md` のアクティブ一覧に表示（`queued` は準備中バッジ表示） |
| **Terminal（終了状態）** | `('completed', 'failed', 'abandoned')` | 終了済みとしてアーカイブ対象・`worktree` 解放対象とする |

### 2.3 エスカレーション・人間ゲート遷移 (`gates.status`)

```mermaid
stateDiagram-v2
    [*] --> open: Worker が ask 送信 / Secretary が gate-create 実行
    open --> awaiting_user: Secretary が選択肢を整形し人間へ通知 (statusBar=urgent)
    awaiting_user --> resolved: 人間が回答・承認 (Cockpit UI またはチャット返答)
    awaiting_user --> cancelled: 人間がタスク中止を選択
    resolved --> [*]: Orca reply / gate-resolve で Worker 再開
    cancelled --> [*]: Worker 停止 & Run を abandoned へ
```

### 2.4 ナレッジ自己成長ループ遷移 (`knowledge_items.status`)

```mermaid
stateDiagram-v2
    [*] --> raw: Worker が完了前に .org/knowledge/raw/ へ学びを出力
    raw --> curating: raw 件数 >= 閾値 (既定 5) で Curator 起動
    curating --> curated: 重複統合・構造化し .org/knowledge/curated/ へ保存
    curated --> proposal_pending: 同種パターン >= 3件 検出 (スキル/ルール改善案作成)
    proposal_pending --> promoted: 人間が承認 (スキル / CLAUDE.md 更新)
    proposal_pending --> archived: 人間が却下 / 保留
    curated --> [*]: 改善案不要 (知見保存のみ)
    promoted --> [*]
    archived --> [*]
```

---

## 3. SQLite スキーマ定義 (`.org/state.db`)

Plugin Worker は初期化時に以下のスキーマをマイグレーション（`CREATE TABLE IF NOT EXISTS`）します。

```sql
PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;

-- 1. 組織セッション (シングルトン id = 1)
CREATE TABLE IF NOT EXISTS org_sessions (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    status TEXT NOT NULL CHECK (status IN ('IDLE', 'ACTIVE', 'SUSPENDED')) DEFAULT 'IDLE',
    orca_run_id TEXT,                  -- 現在バインドされている Orca Run ID
    current_objective TEXT,            -- 現在の全体目的
    resume_instructions TEXT,          -- /org-suspend 時に記録する再開メモ
    updated_at TEXT NOT NULL,
    suspended_at TEXT,
    resumed_at TEXT
);

-- 2. ワークラン (タスク実行単位)
CREATE TABLE IF NOT EXISTS runs (
    task_id TEXT PRIMARY KEY,          -- kebab-case (例: auth-login-fix)
    orca_run_id TEXT,                  -- Orca orchestration Run ID
    orca_task_id TEXT,                 -- Orca orchestration Task ID
    orca_dispatch_id TEXT,             -- Orca orchestration Dispatch ID
    title TEXT NOT NULL,
    project_slug TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('worker', 'reviewer', 'curator')) DEFAULT 'worker',
    agent_kind TEXT NOT NULL,          -- claude, codex, etc.
    model TEXT,
    status TEXT NOT NULL CHECK (status IN (
        'queued', 'in_use', 'review', 'completed', 'failed', 'suspended', 'abandoned'
    )),
    worktree_path TEXT,
    worktree_id TEXT,
    branch_name TEXT,
    pr_number INTEGER,
    pr_url TEXT,
    pr_state TEXT CHECK (pr_state IN ('open', 'merged', 'closed') OR pr_state IS NULL),
    outcome_note TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    completed_at TEXT
);

-- 3. 人間ゲート (承認・エスカレーション待ち)
CREATE TABLE IF NOT EXISTS gates (
    gate_id TEXT PRIMARY KEY,          -- Orca gate ID または独自 UUID
    task_id TEXT NOT NULL REFERENCES runs(task_id) ON DELETE CASCADE,
    gate_type TEXT NOT NULL CHECK (gate_type IN (
        'task_plan', 'escalation', 'review_ready', 'merge_approval', 'knowledge_promote'
    )),
    question TEXT NOT NULL,
    options_json TEXT,                 -- JSON 配列: ["案A (推奨)", "案B"]
    status TEXT NOT NULL CHECK (status IN ('open', 'awaiting_user', 'resolved', 'cancelled')),
    resolution TEXT,
    created_at TEXT NOT NULL,
    resolved_at TEXT
);

-- 4. 監査・ライフサイクルイベント (Append-only)
CREATE TABLE IF NOT EXISTS events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    event_type TEXT NOT NULL,          -- run_queued, worker_started, tool_denied, gate_created, etc.
    task_id TEXT,
    actor TEXT NOT NULL,               -- secretary, worker:<id>, plugin-hook, user
    payload_json TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_runs_status ON runs(status);
CREATE INDEX IF NOT EXISTS idx_gates_status ON gates(status);
CREATE INDEX IF NOT EXISTS idx_events_task_id ON events(task_id);
```

---

## 4. TypeScript 共有型定義（Plugin Worker / Panel 共通）

```typescript
export type OrgSessionStatus = 'IDLE' | 'ACTIVE' | 'SUSPENDED';

export type WorkRunStatus =
  | 'queued'
  | 'in_use'
  | 'review'
  | 'completed'
  | 'failed'
  | 'suspended'
  | 'abandoned';

export type AgentRole = 'secretary' | 'worker' | 'reviewer' | 'curator';

export type GateType =
  | 'task_plan'
  | 'escalation'
  | 'review_ready'
  | 'merge_approval'
  | 'knowledge_promote';

export interface CockpitStateSnapshot {
  session: {
    status: OrgSessionStatus;
    orcaRunId: string | null;
    currentObjective: string | null;
    updatedAt: string;
  };
  activeRuns: Array<{
    taskId: string;
    title: string;
    role: AgentRole;
    agentKind: string;
    status: WorkRunStatus;
    branchName: string | null;
    prUrl: string | null;
    updatedAt: string;
  }>;
  pendingGates: Array<{
    gateId: string;
    taskId: string;
    gateType: GateType;
    question: string;
    options: string[];
    createdAt: string;
  }>;
  knowledgeStats: {
    rawCount: number;
    curateThreshold: number;
    curatedCount: number;
  };
}
```
