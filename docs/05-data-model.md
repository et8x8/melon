# 05. データモデル

## 保存場所

Pod のデータはすべて `~/.pod` ディレクトリに置きます。環境変数 `POD_HOME` があれば、その値を使います。対象リポジトリの中には何も書きません(REQ-207)。

```text
~/.pod/
├── config.json                 設定(人間が編集する。なければ既定値)
├── bin/
│   └── podctl                  podctl コマンドの起動スクリプト(プラグインが書き出す)
└── runs/
    └── r-261122-k3x9/          実行ごとのディレクトリ(名前は実行 ID)
        ├── request.json        開発依頼(作成後は変更しない)
        ├── run.json            実行の現在の状態(正本)
        ├── run.lock            排他制御用のロックファイル(更新中だけ存在する)
        ├── events.jsonl        イベントの記録(追記のみ)
        ├── plans/
        │   ├── v1.json         計画の版 1 の内容(提出後は変更しない)
        │   └── v2.json
        ├── briefs/
        │   ├── lead.md         統括の指示書
        │   ├── t1-a1.md        試行ごとの指示書
        │   └── review-c1-a1.md
        ├── attempts/
        │   └── t1-a1/
        │       ├── report.md       worker_done の本文(受け取ったまま)
        │       └── inspection.json 試行の検査結果
        ├── candidates/
        │   └── c1/
        │       ├── verify-1.log    検証コマンド 1 番目の出力(末尾を長さ制限して保存)
        │       └── diffstat.txt    基準コミットからの差分の統計(git diff --stat)
        └── tmp/                    Orca に渡す一時ファイル(--spec-file、--body-file)
```

ファイルはすべて UTF-8、改行は LF です。JSON は 2 スペースでインデントします。

## 型の定義

形式は TypeScript の型で示します。実装では `src/core/schema/` モジュールに zod のスキーマとして同じ内容を定義し、ファイルの読み込み時と `podctl` コマンドの入力時に検査します。`schema` フィールドは形式の版で、初版はすべて `1` です。日時は ISO 8601 形式の UTC の文字列(例: `2026-11-22T03:04:05.678Z`)です。

### 設定 `config.json`

```ts
interface Config {
  schema: 1;
  roles: {
    lead: RoleConfig;
    implementer: RoleConfig;
    reviewer: RoleConfig;
  };
  maxParallelWorkers: number;   // 同時に動かす担当(実装担当とレビュー担当)の上限。既定 3、1〜8
  maxAttemptsPerTask: number;   // タスクごと・成果候補ごとの試行の上限。既定 3、1〜10
  maxTasksPerPlan: number;      // 計画のタスク数の上限。既定 20、1〜50
  verifyTimeoutSec: number;     // 検証コマンド 1 つあたりの時間制限。既定 1800
  verifyLogMaxBytes: number;    // 検証コマンドの出力を保存する上限(末尾を残す)。既定 1048576
  worktreeSetup: "run" | "skip" | "inherit"; // orca worktree create の --setup。既定 "inherit"
  orcaCommand: string;          // orca コマンドのパス。既定 "orca"
}

interface RoleConfig {
  agent: string;          // Orca のエージェント ID。"claude" または "codex"。既定 "claude"
  model: string | null;   // 指定すると --model に渡す。既定 null
  effort: string | null;  // 指定すると --effort に渡す。model が null なら無視する。既定 null
}
```

`config.json` がないか、一部の項目がない場合は既定値を使います。値が範囲外なら、`podctl` コマンドとプラグインはエラー(`config_invalid`)を出して動作しません。

### 開発依頼 `request.json`

```ts
interface Request {
  schema: 1;
  repoId: string;          // Orca のリポジトリ ID(orca repo list の id)
  repoPath: string;        // リポジトリの絶対パス
  baseBranch: string;      // 基準ブランチ名(例 "main")
  baseCommit: string;      // 作成時に基準ブランチを解決したコミット(40 桁の 16 進)
  purpose: string;         // 目的。1〜4000 文字
  scope: string[];         // 変更範囲の glob。1〜50 個、各 1〜200 文字
  acceptance: string;      // 完了条件。1〜4000 文字
  verifyCommands: string[];// 検証コマンド。0〜10 個、各 1〜500 文字
  createdAt: string;
}
```

glob の文法は [04-state-machines.md](04-state-machines.md) の「変更範囲の包含」を参照してください。先頭の `/`、`..` を含む glob は受け付けません。

### 計画の版 `plans/v<n>.json`

統括が `podctl plan submit` コマンドで提出する JSON です。提出された内容をそのまま保存します。

```ts
interface PlanInput {
  schema: 1;
  summary: string;         // 計画の要約。1〜4000 文字
  tasks: PlanTask[];       // 1〜maxTasksPerPlan 件。並び順が割り当ての優先順になる
}

interface PlanTask {
  key: string;             // /^t[1-9][0-9]{0,2}$/ 。例 "t1"
  title: string;           // 1〜120 文字
  description: string;     // 担当への作業内容。1〜8000 文字
  scope: string[];         // 変更範囲。1〜20 個
  deps: string[];          // 依存先のタスクのキー。0 個以上
  acceptance: string;      // タスクの完了条件。1〜4000 文字
}
```

計画のハッシュは、`PlanInput` を「キーを辞書順に並べ、空白を入れない JSON」に直列化した UTF-8 のバイト列の SHA-256(16 進 64 桁)です。人間の承認は版の番号とハッシュの両方を記録します。

### 修正タスクの入力

統括が `podctl task add` コマンドで渡す JSON です。

```ts
interface FixTaskInput {
  schema: 1;
  title: string;
  description: string;
  scope: string[];         // 開発依頼の変更範囲に含まれること
  acceptance: string;
  fixFor:
    | { kind: "verify_failed"; candidateId: string }
    | { kind: "review"; candidateId: string; findingIds: string[] }
    | { kind: "handoff_rejected"; candidateId: string };
}
```

修正タスクのキーは `podctl` コマンドが `f1`、`f2`、... の順に付けます。修正タスクの依存先はありません(統合ブランチの先頭から始めるため)。

### 実行 `run.json`

```ts
interface Run {
  schema: 1;
  id: string;              // 実行 ID
  rev: number;             // 更新のたびに 1 増える。最初は 1
  lastEventSeq: number;    // 反映済みの最後のイベントの番号
  state: RunState;
  createdAt: string;
  updatedAt: string;
  orca: {
    runId: string | null;          // Orca の Run ID(統括が lead attach するまで null)
    leadTerminal: string | null;   // 統括の端末のハンドル(分かる場合)
  };
  lead: {
    launches: { at: string; worktreePath: string }[]; // 統括を起動した記録
  };
  integration: {
    branch: string;          // "pod/<実行ID>/integration"
    worktreePath: string;
    headCommit: string;      // 統合ブランチの先頭(podctl が最後に確認した値)
  };
  plans: PlanVersionMeta[];
  activePlanVersion: number | null; // 承認済みの版
  tasks: Task[];
  attempts: Attempt[];
  candidates: Candidate[];
  attentions: Attention[];
  decisions: Decision[];
  verifyRunner: { pid: number; candidateId: string; startedAt: string } | null;
  cancel: { requestedAt: string; forcedAt: string | null } | null;
  counters: { fix: number; candidate: number; attention: number; decision: number };
}

type RunState =
  | "planning" | "awaiting_plan_approval" | "executing" | "reviewing"
  | "awaiting_handoff_approval" | "completed" | "cancelling" | "cancelled";

interface PlanVersionMeta {
  version: number;
  status: "submitted" | "approved" | "rejected" | "superseded";
  hash: string;
  submittedAt: string;
  decisionId: string | null;  // 承認・差し戻しの判断の ID
}

interface Task {
  key: string;             // "t1" など、修正タスクは "f1" など
  kind: "implement" | "fix";
  title: string;
  description: string;
  scope: string[];
  deps: string[];
  acceptance: string;
  status: "pending" | "ready" | "running" | "merged" | "failed" | "cancelled";
  planVersion: number | null;      // 内容を取った計画の版(修正タスクは null)
  fixFor: FixTaskInput["fixFor"] | null;
  attemptIds: string[];            // 古い順
  mergedCommit: string | null;     // マージ後の統合ブランチの先頭
}

interface Attempt {
  id: string;              // タスクの試行 "t1-a1"、レビューの試行 "review-c1-a1"
  kind: "task" | "review";
  taskKey: string | null;
  candidateId: string | null;
  no: number;              // 1 から
  status: "starting" | "running" | "accepted" | "rejected" | "failed"
        | "lost" | "start_failed" | "stopped" | "abandoned";
  role: "implementer" | "reviewer";
  agent: string;
  model: string | null;
  effort: string | null;
  branch: string;
  worktreePath: string | null;     // ワークツリーを作れなかった場合は null
  startCommit: string;             // 作業ブランチの起点
  orcaTaskId: string | null;
  dispatchIds: string[];           // 起動のたびに追加。最後が現在の Dispatch
  pendingRequestId: string | null; // 結果不明になった Orca の操作の request ID
  orcaFenced: boolean;             // abandoned の試行について worker-abandon を実行済みか
  startingPid: number | null;      // starting の間、起動を進めている podctl のプロセス ID
  startedAt: string;
  endedAt: string | null;
  endReason: EndReason | null;
  report: {
    messageId: string;
    receivedAt: string;
    outcome: "succeeded" | "failed";
    file: string;          // "attempts/<id>/report.md"
  } | null;
  inspection: Inspection | null;
}

type EndReason =
  | "accepted" | "worker_failed" | "report_invalid" | "report_mismatch"
  | "no_commits" | "dirty_worktree" | "branch_moved" | "scope_violation"
  | "merge_conflict" | "review_modified" | "worker_lost" | "start_failed"
  | "stopped" | "abandoned";

interface Inspection {
  ok: boolean;
  problems: { code: EndReason; detail: string }[];
  headCommit: string | null;
  actualChangedFiles: string[];    // git diff --name-only <統合ブランチの先頭>...<headCommit>(08 の検査 6)
  reportedChangedFiles: string[];  // 報告の changedFiles
}

interface Candidate {
  id: string;              // "c1"、"c2"、...
  commit: string;          // 統合ブランチのコミット
  status: "verifying" | "verified" | "verify_failed" | "in_review"
        | "changes_requested" | "review_passed" | "handed_off"
        | "handoff_rejected" | "cancelled";
  createdAt: string;
  verify: {
    command: string;
    exitCode: number | null;   // 時間切れ・起動失敗は null
    timedOut: boolean;
    durationMs: number;
    logFile: string;           // "candidates/<id>/verify-<n>.log"
  }[];
  verifyRestarts: number;      // 検証プロセスを起動し直した回数(上限 1)
  reviewAttemptIds: string[];
  findings: Finding[];          // 採用したレビューの所見
  verdict: "approve" | "changes_requested" | null;
}

interface Finding {
  id: string;              // レビュー担当が付けた "F1" など
  severity: "blocking" | "non_blocking";
  file: string | null;
  line: number | null;
  summary: string;
  suggestion: string | null;
}

interface Attention {
  id: string;              // "q1"、"q2"、...
  kind: "plan_approval" | "handoff_approval" | "question" | "agent_waiting" | "failure";
  status: "open" | "resolved";
  summary: string;         // 1〜500 文字
  createdAt: string;
  resolvedAt: string | null;
  note: string | null;     // 解決時のメモ
  ref: {
    planVersion?: number;
    candidateId?: string;
    attemptId?: string;
    messageId?: string;    // Orca のメッセージ ID(question)
    terminalId?: string;   // エージェントの端末(agent_waiting)
  };
}

interface Decision {
  id: string;              // "d1"、"d2"、...
  kind: "plan.approve" | "plan.reject" | "handoff.approve" | "handoff.reject"
      | "run.cancel" | "run.cancel.force";
  at: string;
  via: "panel";            // 初版は Pod パネルからだけ
  target:
    | { planVersion: number; planHash: string }
    | { candidateId: string; commit: string }
    | { runId: string };
  reason: string | null;   // 差し戻し・中止の理由(差し戻しは必須)
}
```

### 報告の JSON

実装担当とレビュー担当が `worker_done` の本文に入れる JSON です。テンプレートは [03-roles.md](03-roles.md) にあります。

```ts
interface WorkerReport {
  podReport: 1;
  runId: string;
  taskKey: string;
  attemptNo: number;
  outcome: "succeeded" | "failed";
  headCommit: string;      // 40 桁の 16 進。outcome が failed なら空文字でもよい
  changedFiles: string[];
  verification: { command: string; exitCode: number; summary: string }[];
  remaining: string[];
  knowledge: string[];
}

interface ReviewReport {
  podReview: 1;
  runId: string;
  candidateId: string;
  candidateCommit: string;
  verdict: "approve" | "changes_requested";
  findings: Finding[];
}
```

`ReviewReport` は、`verdict` が `approve` なのに `blocking` の所見がある場合、`verdict` を `changes_requested` として扱い、食い違いを検査結果に残します。

### イベント `events.jsonl`

1 行に 1 つの JSON です。状態を変えるたびに 1 行以上を追記します。

```ts
interface PodEvent {
  seq: number;             // 1 から連番
  at: string;
  actor: "human" | "lead" | "next" | "verify" | "create" | "plugin";
  type: string;            // 遷移のイベント名(例 "plan.submit"、"attempt.accepted")、
                           // または記録だけのもの(例 "report.duplicate"、"orca.error")
  data: Record<string, unknown>;
}
```

## ID とファイル名の規則

| 対象 | 形式 | 例 |
| --- | --- | --- |
| 実行 ID | `r-` + 作成日(UTC、`yyMMdd`)+ `-` + 小文字英数字 4 文字(乱数) | `r-261122-k3x9` |
| タスクのキー | 計画のタスク `t<番号>`、修正タスク `f<番号>` | `t1`、`f2` |
| 試行 ID | タスク `<タスクのキー>-a<番号>`、レビュー `review-<成果候補 ID>-a<番号>` | `t1-a2`、`review-c1-a1` |
| 成果候補 ID | `c<番号>` | `c1` |
| 判断待ち ID | `q<番号>` | `q3` |
| 判断 ID | `d<番号>` | `d1` |

ブランチとワークツリーの名前は [08-git-workflow.md](08-git-workflow.md) にあります。

## 排他制御と書き込み

`run.json` は、統括の `podctl` コマンド、検証プロセス、プラグインのワーカーの 3 者が更新します。更新は必ず次の手順で行います(`src/core/store/` モジュール)。

1. `run.lock` を排他作成(`open` の `wx` フラグ)する。中身は `{"pid": <プロセス ID>, "at": "<日時>"}`。すでにあれば 100 ミリ秒ごとに最大 10 秒待つ。中身の `pid` のプロセスが存在しない場合、または `at` が 60 秒より古い場合は、古いロックとして削除してから作り直す(削除したことをイベント `lock.stale_removed` に記録する)。
2. `run.json` を読み、`events.jsonl` の末尾に `lastEventSeq` より大きい `seq` のイベントがあれば、反映されなかったイベントとして `events.orphan.jsonl` に移す。
3. 遷移関数で新しい状態を計算する。拒否されたら、ロックを外してエラーを返す。
4. イベントを `events.jsonl` に追記し、`fsync` する。
5. `rev` と `lastEventSeq` を更新した `run.json` を、同じディレクトリの一時ファイルに書いて `fsync` し、`rename` で置き換える。
6. ロックを削除する。

読み取りだけの処理(Pod パネルの表示、`podctl status`)はロックを取らずに `run.json` を読みます。`rename` で置き換えるため、書きかけの内容を読むことはありません。

ロックを持ったまま時間のかかる処理(Orca の CLI の呼び出し、検証コマンドの実行)をしてはなりません。時間のかかる処理は「ロックを取って意図を記録 → ロックを外して処理 → ロックを取って結果を記録」の 3 段で行います。たとえば試行の起動では、試行を `starting` で記録してから `worker-start` を呼び、結果を記録します。途中で落ちた場合の扱いは [09-failure-recovery.md](09-failure-recovery.md) にあります。

## 秘密情報

- 指示書、報告、イベントには、開発依頼と計画の文章、エージェントの報告をそのまま入れる。秘密情報を書かないことは、人間と各役割の指示書で求める(REQ-205)。
- 検証コマンドの出力は、`verifyLogMaxBytes` を超えたら末尾だけを残す。Pod パネルには末尾 200 行だけを表示する。
- Pod は環境変数の値を記録しない。検証コマンドは、統合用ワークツリーで `podctl verify-runner` コマンドを起動したプロセスの環境をそのまま引き継いで実行する。
