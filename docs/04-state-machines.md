# 04. 状態遷移

Pod は、実行・計画・タスク・試行・成果候補・判断待ちの 6 種類の対象に状態を持たせます。状態の値は英小文字の識別子で保存し、Pod パネルでは日本語の表示名を出します。

すべての状態遷移は pod-core の `src/core/machine/` モジュールの遷移関数を通します。遷移関数は「現在の状態、イベント、前提条件」を検査し、満たさなければエラー(`invalid_transition`)を返して状態を変えません。この文書の遷移表にない遷移は、すべて禁止です。

遷移を起こす主体(表の「主体」列)は次のとおりです。

| 主体 | 意味 |
| --- | --- |
| 人間 | Pod パネルの操作。プラグインのワーカーが記録する。 |
| 統括 | 統括が実行する `podctl` コマンド。 |
| next | 統括が実行する `podctl next` コマンドが、規則に従って自動で行う遷移。 |
| 検証 | 検証を実行する `podctl verify-runner` コマンドのバックグラウンドプロセス。 |
| 作成 | 実行の作成処理(プラグインのワーカー)。 |

## 実行

```mermaid
stateDiagram-v2
  [*] --> planning: 作成
  planning: planning 計画中
  awaiting_plan_approval: awaiting_plan_approval 計画の承認待ち
  executing: executing 実行中
  reviewing: reviewing レビュー中
  awaiting_handoff_approval: awaiting_handoff_approval 成果の承認待ち
  completed: completed 完了
  cancelling: cancelling 中止処理中
  cancelled: cancelled 中止

  planning --> awaiting_plan_approval: 計画を提出(統括)
  awaiting_plan_approval --> executing: 計画を承認(人間)
  awaiting_plan_approval --> planning: 差し戻し、承認済みの版なし(人間)
  awaiting_plan_approval --> executing: 差し戻し、承認済みの版あり(人間)
  executing --> awaiting_plan_approval: 計画の改訂を提出(統括)
  executing --> reviewing: 検証済みの成果候補でレビュー開始(next)
  reviewing --> executing: 必須の所見あり(next)
  reviewing --> awaiting_handoff_approval: 必須の所見なし(next)
  reviewing --> reviewing: レビューの試行が不採用(next)
  awaiting_handoff_approval --> completed: 成果を承認(人間)
  awaiting_handoff_approval --> executing: 成果を差し戻し(人間)

  planning --> cancelling: 中止(人間)
  awaiting_plan_approval --> cancelling: 中止(人間)
  executing --> cancelling: 中止(人間)
  reviewing --> cancelling: 中止(人間)
  awaiting_handoff_approval --> cancelling: 中止(人間)
  cancelling --> cancelled: 全試行が停止(next)、または中止の確定(人間)

  completed --> [*]
  cancelled --> [*]
```

| # | 現在 | イベント | 主体 | 前提条件 | 次 | 副作用 |
| --- | --- | --- | --- | --- | --- | --- |
| R1 | (なし) | 実行の作成 | 作成 | 開発依頼の入力が検査に通る([05-data-model.md](05-data-model.md) の `request`)。基準ブランチがコミットに解決できる | `planning` | 基準コミットの固定、統合用ワークツリーの作成、統括の起動 |
| R2 | `planning` | `plan.submit` | 統括 | 計画が検査に通る(下の「計画の検査」) | `awaiting_plan_approval` | 計画の新しい版を保存。判断待ち(計画の承認)を開く。通知 |
| R3 | `awaiting_plan_approval` | `plan.approve` | 人間 | 承認対象の版が最新の提出版で、内容のハッシュが一致する | `executing` | 版を `approved` にし、それまでの承認済みの版を `superseded` にする。計画の差分をタスクに反映(下の「計画の反映」)。判断待ちを閉じる。統括にメール |
| R4 | `awaiting_plan_approval` | `plan.reject` | 人間 | 理由が空でない。承認済みの版がない | `planning` | 版を `rejected` にする。判断待ちを閉じる。統括にメール |
| R5 | `awaiting_plan_approval` | `plan.reject` | 人間 | 理由が空でない。承認済みの版がある | `executing` | 版を `rejected` にする。承認済みの版のまま続ける。判断待ちを閉じる。統括にメール |
| R6 | `executing` | `plan.submit` | 統括 | 計画が検査に通る。改訂の制約(下の「計画の改訂」)を満たす | `awaiting_plan_approval` | R2 と同じ。動いている試行はそのまま続く。新しい試行は始めない |
| R7 | `executing` | `review.start` | next | 最新の成果候補が `verified` で、そのコミットが統合ブランチの先頭と一致する | `reviewing` | レビューの試行を始める |
| R8 | `reviewing` | `review.completed` | next | レビューの試行が採用され、必須の所見がある | `executing` | 成果候補を `changes_requested` にする。`leadTodo` に修正タスクの追加を出す |
| R9 | `reviewing` | `review.completed` | next | レビューの試行が採用され、必須の所見がない | `awaiting_handoff_approval` | 成果候補を `review_passed` にする。判断待ち(成果の承認)を開く。通知 |
| R10 | `awaiting_handoff_approval` | `handoff.approve` | 人間 | 承認対象の成果候補が `review_passed` で、そのコミットが統合ブランチの先頭と一致する | `completed` | 成果候補を `handed_off` にする。判断待ちを閉じる。統括にメール |
| R11 | `awaiting_handoff_approval` | `handoff.reject` | 人間 | 理由が空でない | `executing` | 成果候補を `handoff_rejected` にする。判断待ちを閉じる。統括にメール(理由付き) |
| R12 | `completed`・`cancelling`・`cancelled` 以外 | `run.cancel` | 人間 | なし | `cancelling` | 開いている判断待ちを閉じる。統括にメール |
| R13 | `cancelling` | `run.cancelled` | next | 動いている試行がない(すべて停止を確認した)。検証プロセスが動いていない | `cancelled` | 終わっていないタスクを `cancelled` にする |
| R14 | `cancelling` | `run.cancel.force` | 人間 | 停止を確認できない試行がある | `cancelled` | 停止を確認できない試行を `abandoned` にする。統括にメール(統括の `podctl next` が `worker-abandon` を実行する) |
| R15 | `reviewing` | `review.attempt_ended` | next | レビューの試行が採用されなかった(`rejected`、`failed`、`lost`、`start_failed`) | `reviewing` | 成果候補を `verified` に戻す。`leadTodo` にレビューのやり直し(`podctl review retry`)を出す |

`reviewing` 中に動いているのはレビューの試行だけです。`reviewing`、`awaiting_handoff_approval` ではタスクの追加(`podctl task add`)も計画の改訂も受け付けません。統合ブランチを動かさないことで、レビューと承認の対象のコミットを固定するためです。

## 計画

```mermaid
stateDiagram-v2
  [*] --> submitted: 提出(統括)
  submitted: submitted 承認待ち
  approved: approved 承認済み
  rejected: rejected 差し戻し
  superseded: superseded 置き換え済み
  submitted --> approved: 承認(人間)
  submitted --> rejected: 差し戻し(人間)
  submitted --> superseded: 承認前に次の版を提出(統括)
  approved --> superseded: 次の版を承認(人間)
  rejected --> [*]
  superseded --> [*]
```

計画は版(1, 2, 3, ...)ごとに保存し、上書きしません。`submitted` の版は同時に 1 つまでです。承認前に統括が次の版を提出すると、前の版は `superseded` になり、承認対象は新しい版になります(実行の状態は `awaiting_plan_approval` のまま)。

### 計画の検査

`podctl plan submit` コマンドは次をすべて検査し、1 つでも満たさなければ、すべての違反を列挙したエラー(`plan_invalid`)を返します。

1. JSON の形式が [05-data-model.md](05-data-model.md) の `plan` に合う。
2. タスクのキー(`t1` など)が計画の中で重複しない。
3. 依存先がすべて計画の中に存在し、依存関係が循環しない。
4. 各タスクの変更範囲が空でなく、開発依頼の変更範囲に含まれる(下の「変更範囲の包含」)。
5. タスクの数が 1 以上、設定の `maxTasksPerPlan`(既定 20)以下。

### 変更範囲の包含

変更範囲はパスの glob の一覧です。glob は `*`(`/` を含まない任意の文字列)、`**`(`/` を含む任意の文字列)、`?`、文字クラス `[...]` を使えます。否定(`!`)は使えません。

「タスクの変更範囲 A が開発依頼の変更範囲 B に含まれる」は、A の各 glob について「A の glob に一致するパスはすべて B のどれかの glob に一致する」ことです。glob どうしの包含を厳密に判定するのは難しいため、次の保守的な判定を使います。

- A の glob の先頭から、最初のワイルドカード(`*`、`?`、`[`)の直前の `/` までを「固定部分」とする。例: `src/auth/**/*.ts` の固定部分は `src/auth/`。
- B のどれかの glob について、(1)A の glob と B の glob が文字列として等しい、または(2)B の glob が `<固定部分 P>**` の形で、A の固定部分が P で始まる、のどちらかなら、含まれると判定する。
- それ以外は含まれないと判定する。統括には「開発依頼の変更範囲の内側の、より狭い glob で書き直す」よう返す。

例: B が `src/**` なら、A の `src/auth/**`、`src/a.ts` は含まれる。B が `src/*.ts` なら、A の `src/a.ts` は(2)に当たらないため含まれないと判定される(実際は含まれるが、保守的に拒否する)。

### タスクどうしの変更範囲の重なり

同時に動かすタスクは変更範囲が重なってはなりません(REQ-104)。2 つの glob が「重なりうる」の判定も保守的に行います。2 つの glob の固定部分の一方が他方で始まれば重なりうるとし、そうでなければ重ならないとします。例: `src/auth/**` と `src/auth/login.ts` は重なりうる。`src/auth/**` と `src/billing/**` は重ならない。

### 計画の反映

計画の版を承認すると、`podctl` コマンドはその版のタスクを実行のタスクの一覧に反映します。

- 新しいキーのタスクを `pending` で追加する。
- すでにあるキーのタスクで、状態が `pending` または `ready` のものは、内容(タイトル、説明、変更範囲、依存先、完了条件)を新しい版で置き換える。
- 新しい版にないキーのタスクで、状態が `pending` または `ready` のものは `cancelled` にする。

### 計画の改訂

`executing` 中に提出する改訂版は、次の制約を満たさなければなりません(検査エラー `plan_revision_invalid`)。

- 状態が `running`、`merged` のタスクは、すべて同じキーで含まれ、内容が変わっていない。
- 状態が `failed` のタスクは、含めるなら内容を変えてよい(変えた場合、やり直すと新しい内容の指示書になる)。含めなければ承認時に `cancelled` になる。
- 修正タスク(`kind` が `fix`)は計画に含めない。修正タスクは計画の外で管理する。

## タスク

```mermaid
stateDiagram-v2
  [*] --> pending: 計画の承認、または修正タスクの追加
  pending: pending 依存待ち
  ready: ready 割り当て待ち
  running: running 作業中
  merged: merged 統合済み
  failed: failed 失敗
  cancelled: cancelled 取り消し

  pending --> ready: 依存先がすべて merged(next)
  ready --> running: 試行を開始(next)
  running --> merged: 試行が採用され、統合ブランチへのマージに成功(next)
  running --> failed: 試行が不採用・失敗・消失・起動失敗(next)
  running --> running: 起動失敗の試行を再起動(統括)
  failed --> running: やり直しの試行を開始(統括)
  pending --> cancelled: 計画の改訂、または実行の中止
  ready --> cancelled: 計画の改訂、または実行の中止
  failed --> cancelled: 計画の改訂、または実行の中止
  running --> cancelled: 実行の中止で試行が停止
  merged --> [*]
  cancelled --> [*]
```

| # | 現在 | イベント | 主体 | 前提条件 | 次 | 副作用 |
| --- | --- | --- | --- | --- | --- | --- |
| T1 | `pending` | `deps.satisfied` | next | 依存先のタスクがすべて `merged` | `ready` | なし |
| T2 | `ready` | `attempt.start` | next | 実行が `executing`。下の「割り当ての規則」を満たす | `running` | 試行を作って起動する([06-podctl-cli.md](06-podctl-cli.md) の「試行の始め方」) |
| T3 | `running` | `attempt.accepted` | next | 試行の検査に通り、マージに成功した | `merged` | 試行を `accepted` にする。統合ブランチの先頭コミットを記録 |
| T4 | `running` | `attempt.ended` | next | 試行が `rejected`、`failed`、`lost`、`start_failed` のどれかになった | `failed` | `leadTodo` に判断(やり直し、または人間への相談)を出す |
| T5 | `failed` | `task.retry` | 統括 | 実行が `executing`。試行の数が `maxAttemptsPerTask` 未満 | `running` | 新しい試行を作って起動する |
| T6 | `running` | `attempt.restart` | 統括 | 現在の試行が `start_failed`。Orca が同じ Task の再起動を拒否していない | `running` | 同じ試行で、Orca の Task に `--retry-of` を付けて起動し直す |
| T7 | `pending`・`ready`・`failed` | `plan.applied` | 人間(計画の承認) | 承認した版にそのキーがない | `cancelled` | なし |
| T8 | `pending`・`ready`・`failed`・`running` | `run.cancelled` | next | 実行が `cancelling` で、試行の停止を確認した | `cancelled` | なし |

T4 のとき、試行の数が `maxAttemptsPerTask` に達していれば、`podctl` コマンドは T5 を拒否します。統括は判断待ち(`kind` が `failure`)を開いて人間に相談します。人間ができることは、計画の改訂を統括に指示する(タスクを分ける、変更範囲を変える)か、実行を中止することです。

### 割り当ての規則

`podctl next` コマンドは、`ready` のタスクを計画の順番(タスクの一覧の並び順)に見て、次をすべて満たすものから試行を始めます。

1. 実行が `executing`(`awaiting_plan_approval` の間は始めない)。
2. `running` の試行(レビューの試行を含む)の数が設定の `maxParallelWorkers`(既定 3)未満。
3. 変更範囲が、`running` のどのタスクの変更範囲とも重ならない。
4. 統合用ワークツリーに未 commit の変更がない([08-git-workflow.md](08-git-workflow.md))。

## 試行

試行は、タスクの試行(実装担当)と、レビューの試行(レビュー担当)の 2 種類です。状態の定義は共通です。

```mermaid
stateDiagram-v2
  [*] --> starting: 作成
  starting: starting 起動中
  running: running 作業中
  accepted: accepted 採用
  rejected: rejected 不採用
  failed: failed 失敗報告
  lost: lost 消失
  start_failed: start_failed 起動失敗
  stopped: stopped 停止
  abandoned: abandoned 放棄

  starting --> running: worker-start が ready を返した
  starting --> start_failed: worker-start が失敗した
  start_failed --> starting: 再起動(統括)
  running --> accepted: 成功の報告が検査に通った(next)
  running --> rejected: 成功の報告が検査に通らない、またはマージで競合(next)
  running --> failed: 失敗の報告(next)
  running --> lost: Orca が担当の終了または消失を報告し、報告がない(next)
  starting --> stopped: 中止で停止を確認(next)
  running --> stopped: 中止で停止を確認(next)
  running --> abandoned: 中止の確定(人間)
  accepted --> [*]
  rejected --> [*]
  failed --> [*]
  lost --> [*]
  stopped --> [*]
  abandoned --> [*]
```

| # | 現在 | イベント | 前提条件 | 次 |
| --- | --- | --- | --- | --- |
| A1 | `starting` | `worker.ready` | `worker-start` の結果が成功(終了コード 0) | `running` |
| A2 | `starting` | `worker.start_failed` | `worker-start` の結果が失敗、または結果不明で `request-show` でも成功を確認できない | `start_failed` |
| A3 | `start_failed` | `attempt.restart` | 統括の `podctl attempt restart` | `starting` |
| A4 | `running` | `report.succeeded` | この試行の Dispatch からの `worker_done`(`outcome` が `succeeded`)があり、試行の検査に通る | `accepted` |
| A5 | `running` | `report.succeeded` | 同上だが、検査に通らない、またはマージで競合した | `rejected` |
| A6 | `running` | `report.failed` | この試行の Dispatch からの `worker_done`(`outcome` が `failed`) | `failed` |
| A7 | `running` | `worker.gone` | `worker-show` が担当の終了(`exited`)または消失(`lost`)を示し、`worker_done` がない | `lost` |
| A8 | `starting`・`running` | `worker.stopped` | 実行が `cancelling` で、`worker-stop` が停止を確認した | `stopped` |
| A9 | `starting`・`running` | `run.cancel.force` | 実行の中止の確定 | `abandoned` |

- A4〜A6 で、`worker_done` の Dispatch ID が試行に記録した Dispatch ID と一致しないものは無視します(古い試行の報告。REQ-202)。
- 同じ Dispatch から `worker_done` が 2 通以上届いた場合は、最初の 1 通だけを使います。2 通目以降はイベントとして記録するだけです。
- 沈黙、タイムアウト、生存を確認できない(`unverifiable`)ことだけでは A7 にしません(Orca の指示)。

## 成果候補

```mermaid
stateDiagram-v2
  [*] --> verifying: 作成(next)
  verifying: verifying 検証中
  verified: verified 検証成功
  verify_failed: verify_failed 検証失敗
  in_review: in_review レビュー中
  changes_requested: changes_requested 修正要求
  review_passed: review_passed レビュー通過
  handed_off: handed_off 引き渡し済み
  handoff_rejected: handoff_rejected 引き渡し差し戻し
  cancelled: cancelled 取り消し

  verifying --> verified: 全検証コマンドが成功(検証)
  verifying --> verify_failed: 失敗した検証コマンドがある(検証)
  verified --> in_review: レビューの試行を開始(next)
  in_review --> verified: レビューの試行が採用されなかった(next)
  in_review --> changes_requested: 必須の所見あり(next)
  in_review --> review_passed: 必須の所見なし(next)
  review_passed --> handed_off: 成果を承認(人間)
  review_passed --> handoff_rejected: 成果を差し戻し(人間)
  verifying --> cancelled: 実行の中止
  verified --> cancelled: 実行の中止
  in_review --> cancelled: 実行の中止
  review_passed --> cancelled: 実行の中止
```

- `podctl next` コマンドは、実行が `executing` で、次をすべて満たすと成果候補を作ります。修正タスクを含むすべてのタスクが `merged` か `cancelled` である。`merged` のタスクが 1 件以上ある。統合ブランチの先頭コミットについての成果候補がまだない。
- 成果候補は統合ブランチの特定のコミットに対応し、そのコミットは変わりません。統合ブランチが進んだら、新しい成果候補を作ります。
- `in_review` のレビューの試行が採用されなかった(`rejected`、`failed`、`lost`、`start_failed`)場合は `verified` に戻し、`leadTodo` にレビューのやり直し(`podctl review retry`)を出します。レビューの試行の数が `maxAttemptsPerTask` に達したら、判断待ち(`kind` が `failure`)にします。
- `verify_failed`、`changes_requested`、`handoff_rejected` になると、`leadTodo` に修正タスクの追加を出します。統括が修正タスクを追加し、それが統合されると、次の成果候補ができます。

## 判断待ち

判断待ちは、人間の判断が必要な事項の記録です。Pod パネルに一覧を表示し、通知とステータスバーの件数の元になります。

```mermaid
stateDiagram-v2
  [*] --> open: 発生
  open: open 未解決
  resolved: resolved 解決
  open --> resolved: 解決(人間の判断、または統括の podctl attention resolve)
  resolved --> [*]
```

| `kind` | 意味 | 開く主体 | 閉じる主体 |
| --- | --- | --- | --- |
| `plan_approval` | 計画の承認待ち | `podctl plan submit`(R2、R6) | 計画の承認・差し戻し(R3〜R5) |
| `handoff_approval` | 成果の承認待ち | next(R9) | 成果の承認・差し戻し(R10、R11) |
| `question` | 担当からの質問で、統括が人間に尋ねているもの | 統括の `podctl attention open` | 統括の `podctl attention resolve` |
| `agent_waiting` | 担当が権限の確認などで人間の操作を待っている | プラグインのワーカー(エージェントの状態が `waiting` または `blocked` になった。[07-orca-plugin.md](07-orca-plugin.md)) | プラグインのワーカー(状態が `working` または `done` に戻った) |
| `failure` | 自動では進められない失敗(試行の回数の上限、Orca の操作の結果不明、停止を確認できないなど) | next、または統括の `podctl attention open` | 統括の `podctl attention resolve`、または実行の中止 |

実行が `completed` または `cancelled` になると、開いている判断待ちをすべて閉じます。
