# 06. `podctl` コマンドの仕様

`podctl` コマンドは、統括が Pod の状態を読み書きし、進行を進めるための CLI です。人間の判断を記録する機能は持ちません(REQ-201)。人間の判断はプラグインのワーカーが pod-core の関数を直接呼んで記録します([07-orca-plugin.md](07-orca-plugin.md))。

## 共通の約束

- 起動: `~/.pod/bin/podctl <コマンド> [オプション]`。
- 出力: 標準出力に JSON を 1 つだけ出す。人間向けのログは標準エラーに出す。
- 成功: `{"ok": true, "data": {...}, "leadTodo": [...]}`、終了コード 0。
- 失敗: `{"ok": false, "error": {"code": "<コード>", "message": "<日本語の説明>", "details": {...}}, "leadTodo": [...]}`、終了コード 1。引数の誤りは終了コード 2、ロックの待ち時間切れは終了コード 3。
- `leadTodo` は統括がすべきことの配列。各要素は `{"code": "<コード>", "instruction": "<統括への日本語の指示>", "refs": {...}}`。`instruction` は、指示書を読み直さなくても実行できる具体的な文にする(実行するコマンドの例を含める)。
- すべてのコマンドは `--run <実行ID>` を取る(`plan schema`、`task schema`、`doctor` を除く)。省略した場合、現在のディレクトリが実行の統合用ワークツリーなら、その実行を使う。
- 引数の文字列は、ファイルで渡すもの(`--file`)を除いて 1000 文字まで。

## コマンドの一覧

| コマンド | 使う主体 | 概要 |
| --- | --- | --- |
| `podctl lead attach` | 統括 | 統括を Orca の Run に結び付ける |
| `podctl lead brief` | 統括 | 統括の指示書を表示する |
| `podctl status` | 統括 | 実行の状態の要約を表示する |
| `podctl next` | 統括 | 規則で決まる進行をすべて行い、統括の仕事を返す |
| `podctl plan schema` | 統括 | 計画の形式と記入例を表示する |
| `podctl plan submit` | 統括 | 計画(または改訂)を提出する |
| `podctl task schema` | 統括 | 修正タスクの形式と記入例を表示する |
| `podctl task add` | 統括 | 修正タスクを追加する |
| `podctl task retry` | 統括 | 失敗したタスクの新しい試行を始める |
| `podctl attempt restart` | 統括 | 起動に失敗した試行を起動し直す |
| `podctl review retry` | 統括 | 採用されなかったレビューの新しい試行を始める |
| `podctl attention open` | 統括 | 判断待ちを開く(`question`、`failure`) |
| `podctl attention resolve` | 統括 | 判断待ちを閉じる(`question`、`failure`) |
| `podctl verify-runner` | 内部 | 検証コマンドを実行する(`podctl next` がバックグラウンドで起動する) |
| `podctl doctor` | 人間・統括 | 動作環境を確認する |

## `podctl lead attach`

```text
podctl lead attach --run <実行ID>
```

1. 実行が `completed`、`cancelled` ならエラー `run_finished`。
2. `run.orca.runId` が null なら、`orca orchestration run-create --environment local --objective "pod:<実行ID> <目的の先頭 60 文字>" --json` を実行し、Run ID を記録する。
3. null でなければ(統括の再起動)、`orca orchestration run-use --id <Run ID> --json` を実行して、新しい統括の端末に結び付け直す。
4. `orca orchestration run-current --json` の結果を `data.orcaRun` に入れて返す。
5. `leadTodo` は `podctl next` と同じ規則で作る(計画中なら `write_plan`)。

Orca の Run は、コマンドを実行した端末(統括の端末)に結び付きます。`podctl` コマンドは統括の端末の子プロセスとして動くため、Orca が環境変数などから呼び出し元の端末を判定できる前提です(事前検証 S1)。

## `podctl lead brief`

```text
podctl lead brief --run <実行ID>
```

`briefs/lead.md` の内容を `data.brief` に入れて返す。

## `podctl status`

```text
podctl status --run <実行ID> [--full]
```

`data` に次を入れて返す。状態は変えない。

- `request`: 開発依頼(全項目)
- `state`: 実行の状態
- `plan`: 承認済みの版と、承認待ちの版があればその番号
- `tasks`: キー、種類、タイトル、状態、試行の数、現在の試行の ID と状態
- `candidate`: 最新の成果候補の ID、コミット、状態、検証の結果、所見の数
- `attentions`: 開いている判断待ち
- `--full` のときは、計画の全タスクの内容、全試行の検査結果、全所見も入れる

`leadTodo` は返さない(空配列)。

## `podctl next`

```text
podctl next --run <実行ID>
```

その時点で規則から決まる進行をすべて行い、AI の判断が必要なことを `leadTodo` に返します。何度実行しても安全(同じ状態なら同じ結果)でなければなりません。処理は次の順番で行い、各段階の結果を `data.actions` に追記します。

### 手順 1: 終了した実行

実行が `completed` なら `leadTodo` に `run_finished`(人間に完了を伝えて終わる)を出して終わる。`cancelled` なら、`abandoned` で `orcaFenced` が false の試行について `orca orchestration worker-abandon --dispatch <現在の Dispatch ID> --json` を実行して `orcaFenced` を true にし、`run_finished` を出して終わる。

### 手順 2: 統合ブランチの確認

統合ブランチの先頭コミットを `git rev-parse` で読み、`run.integration.headCommit` と比べる。違えば Pod 以外が統合ブランチを動かしたので、判断待ち(`failure`、要約「統合ブランチが Pod 以外の操作で変更された」)を開き、`leadTodo` に `integration_moved`(人間に報告して指示を待つ)を出して終わる。以降の手順は行わない。

### 手順 3: 動いている試行の回収

`starting` と `running` の試行それぞれについて:

1. `starting` の試行は、[09-failure-recovery.md](09-failure-recovery.md) の「起動の途中で止まった試行」の手順で、`running` か `start_failed` に確定させる(確定できなければそのままにして次の試行に進む)。
2. `orca orchestration inbox --run <Run ID> --full --json --limit 500` を(このコマンドの実行中に 1 回だけ)読み、`type` が `worker_done` で、Dispatch ID が試行の現在の Dispatch ID と一致するメッセージを探す。
3. 見つかれば:
   - 本文を `attempts/<試行ID>/report.md` に保存する。
   - `outcome` が `failed` なら試行を `failed`(`worker_failed`)にする。
   - `outcome` が `succeeded` なら、タスクの試行は [08-git-workflow.md](08-git-workflow.md) の「試行の検査」と「統合」を、レビューの試行は「レビューの試行の検査」を行い、結果に従って `accepted` または `rejected` にする。
   - 同じ Dispatch ID の 2 通目以降のメッセージは、イベント `report.duplicate` を記録するだけにする。
4. 見つからなければ `orca orchestration worker-show --dispatch <ID> --json` を読み、担当が終了(`exited`)または消失(`lost`)を示していれば `lost` にする。それ以外(作業中、人間の操作待ち、生存を確認できない)は何もしない。
5. 試行の結果に従い、タスク・成果候補・実行の状態を遷移させる([04-state-machines.md](04-state-machines.md) の T3、T4、R8、R9、R15)。

### 手順 4: 中止処理中の実行

実行が `cancelling` なら:

1. `starting`、`running` の試行それぞれに `orca orchestration worker-stop --dispatch <ID> --json` を実行する。停止を確認できたら `stopped` にする。`stop_unknown` なら試行はそのままにし、判断待ち(`failure`、要約「担当 <試行ID> の停止を確認できない」)を開く。
2. 検証プロセス(`run.verifyRunner`)が動いていれば、そのプロセスグループに SIGTERM を送り、10 秒待っても残っていれば SIGKILL を送る。成果候補を `cancelled` にする。
3. 動いている試行も検証プロセスもなければ、実行を `cancelled` にする(R13)。
4. 停止を確認できない試行が残っていれば、`leadTodo` に `cancel_unconfirmed`(人間に、Pod パネルの「中止を確定」を押すか、担当の端末を確認するよう伝える)を出して終わる。

### 手順 5: 実行中の進行

実行が `executing` なら、次を順に行う。

1. **依存の解決**: `pending` のタスクで、依存先がすべて `merged` のものを `ready` にする(T1)。
2. **失敗したタスク**: `failed` のタスクそれぞれについて、`leadTodo` に `task_failed`(終了の理由と検査の問題点を示し、`podctl task retry` でやり直すか、人間に相談するかを判断させる)を出す。試行の数が `maxAttemptsPerTask` に達していれば、代わりに `task_failed_max`(判断待ち `failure` を開いて人間に相談する)を出す。`start_failed` の試行には `start_failed`(`podctl attempt restart` を案内する)を出す。
3. **割り当て**: 計画の承認待ちの版がなければ、[04-state-machines.md](04-state-machines.md) の「割り当ての規則」に従って `ready` のタスクの試行を始める(下の「試行の始め方」)。
4. **成果候補の作成**: 成果候補を作る条件([04-state-machines.md](04-state-machines.md) の「成果候補」)を満たせば、成果候補を `verifying` で作り、`candidates/<ID>/diffstat.txt` を書き、検証プロセスを起動する(下の「検証の始め方」)。検証コマンドが 0 個なら、検証プロセスを起動せず、ただちに `verified` にする。
5. **レビューの開始**: 統合ブランチの先頭の成果候補が `verified` なら、レビューの試行を始め(下の「試行の始め方」)、成果候補を `in_review`、実行を `reviewing` にする(R7)。
6. **修正の要求**: 統合ブランチの先頭の成果候補が `verify_failed`、`changes_requested`、`handoff_rejected` で、その成果候補を `fixFor` に持つ修正タスクがまだなければ、`leadTodo` に `add_fix_tasks` を出す。`refs` には、失敗した検証コマンドとログファイルのパス、必須の所見、差し戻しの理由を入れる。

### 手順 6: その他の状態

- `planning`: `leadTodo` に `write_plan` を出す。直前の版が差し戻されていれば、その理由を `instruction` に含める。
- `awaiting_plan_approval`、`awaiting_handoff_approval`: `data.waitingFor` に `human` を入れる。`leadTodo` は空。
- `reviewing`: レビューの試行が動いていれば `data.waitingFor` に `reviewer` を入れる。成果候補が `verified` に戻っていれば、`leadTodo` に `review_failed`(`podctl review retry` を案内する。試行の数が上限なら判断待ち `failure` を開く)を出す。

### 試行の始め方

タスクの試行とレビューの試行は、次の手順で始めます。各段階の前後で状態を記録し、途中で落ちても [09-failure-recovery.md](09-failure-recovery.md) の手順で再開できるようにします。

1. (ロック中)試行を `starting` で記録し、`startingPid` に自分のプロセス ID を入れる。試行の番号、役割の設定(エージェント、モデル、推論の強さ)、作業ブランチの名前、起点のコミットを決める([08-git-workflow.md](08-git-workflow.md) の「名前の規則」)。タスクの試行の起点は統合ブランチの先頭(`--continue` のときは前回の作業ブランチの先頭)、レビューの試行の起点は成果候補のコミット。
2. `orca worktree create --repo path:<リポジトリ> --name <ワークツリー名> --branch <作業ブランチ> --base-branch <起点のコミット> --parent-worktree path:<統合用ワークツリー> --setup <worktreeSetup> --json` でワークツリーを作り、パスを記録する。
3. 指示書を [03-roles.md](03-roles.md) のテンプレートから作り、`briefs/<試行ID>.md` に保存する。
4. `orca orchestration task-create --environment local --run <Run ID> --task-title "<実行ID> <試行ID> <タスクのタイトル>" --display-name "<実行ID> <試行ID>" --spec-file briefs/<試行ID>.md [--parent <前回の試行の Orca の Task ID>] --json` で Orca の Task を作り、ID を記録する。
5. `orca orchestration worker-start --environment local --run <Run ID> --task <Orca の Task ID> --worktree path:<ワークツリー> --agent <エージェント> [--model <モデル> [--effort <強さ>]] --json` で担当を起動する(既存のワークツリーを指定するため、`--display-name` などの作成用のオプションは付けられない)。結果の Dispatch ID を `dispatchIds` に追加し、成功なら `running`、失敗なら `start_failed` にする(どちらでも `startingPid` を null にする)。結果が分からなければ、エラーに含まれる request ID を `pendingRequestId` に記録し、`starting` のままにする。
6. 手順 2 または 4 で失敗したら、試行を `start_failed` にし、作ったワークツリーはそのまま残す(`podctl attempt restart` で続きから行う)。

### 検証の始め方

成果候補を `verifying` で記録したあと、`podctl verify-runner --run <実行ID> --candidate <成果候補ID>` をバックグラウンドで起動します(下の `podctl verify-runner` を参照)。統括のツールの時間制限を受けないように、`podctl next` は検証の完了を待たずに終わります。検証が終わると、検証プロセスが Run にメールを送り、Orca が統括を起こします。

### 出力の例

```json
{
  "ok": true,
  "data": {
    "state": "executing",
    "actions": [
      { "type": "attempt.accepted", "attemptId": "t1-a1", "mergedCommit": "9f1c..." },
      { "type": "attempt.started", "attemptId": "t3-a1", "dispatchId": "dsp_..." }
    ],
    "waitingFor": ["implementer"]
  },
  "leadTodo": [
    {
      "code": "task_failed",
      "instruction": "タスク t2 の試行 t2-a1 は採用されませんでした(変更範囲外の変更: docs/README.md)。指示を見直してやり直す場合は `~/.pod/bin/podctl task retry --run r-261122-k3x9 --task t2 --note \"<担当への注意>\"` を実行してください。計画の見直しが必要なら人間に相談してください。",
      "refs": { "taskKey": "t2", "attemptId": "t2-a1", "endReason": "scope_violation" }
    }
  ]
}
```

### `leadTodo` のコード

| コード | 出す場面 | 統括がすること |
| --- | --- | --- |
| `write_plan` | 計画中 | 計画を作って `podctl plan submit` で提出する |
| `task_failed` | タスクの試行が採用されなかった | 原因を読み、`podctl task retry` でやり直すか、人間に相談する |
| `task_failed_max` | 試行の数が上限に達した | `podctl attention open --kind failure` を実行し、人間に相談する |
| `start_failed` | 担当の起動に失敗した | 出力の `refs.orcaError` を読み、`podctl attempt restart` で起動し直すか、人間に相談する |
| `add_fix_tasks` | 検証の失敗、必須の所見、成果の差し戻し | 修正タスクを作って `podctl task add` で追加する |
| `review_failed` | レビューの試行が採用されなかった | `podctl review retry` でやり直す |
| `integration_moved` | 統合ブランチが Pod 以外で動いた | 人間に報告し、指示を待つ |
| `integration_dirty` | 統合用ワークツリーに Pod 以外の変更がある | 人間に報告し、指示を待つ(統括自身は変更を戻さない) |
| `cancel_unconfirmed` | 中止で停止を確認できない担当がある | 人間に、Pod パネルで中止を確定するか、担当の端末を確認するよう伝える |
| `orca_unknown` | Orca の操作の結果が分からない | 人間に報告し、指示を待つ |
| `notify_human_plan` | 計画を提出した | 人間に、Pod パネルで計画を確認して承認または差し戻すよう伝え、ターンを終える |
| `run_finished` | 実行が完了または中止した | 人間に結果を伝えて、以降は何もしない |

## `podctl plan schema`

```text
podctl plan schema
```

`data.schema` に `PlanInput` の JSON Schema、`data.example` に記入例、`data.rules` に「計画の検査」の規則([04-state-machines.md](04-state-machines.md))を日本語で入れて返す。

## `podctl plan submit`

```text
podctl plan submit --run <実行ID> --file <計画のJSONファイル>
```

1. 実行が `planning`、`awaiting_plan_approval`、`executing` 以外ならエラー `invalid_transition`。
2. ファイルを読み、「計画の検査」を行う。`executing` のときは「計画の改訂」の制約も検査する。違反があればエラー `plan_invalid` または `plan_revision_invalid` で、`details.violations` にすべての違反を入れる。
3. 新しい版として `plans/v<n>.json` に保存し、ハッシュを計算する。`submitted` の版が残っていれば `superseded` にする。
4. 実行を `awaiting_plan_approval` にし、判断待ち(`plan_approval`)を開く(同じ種類の判断待ちが開いていれば、その `ref.planVersion` を新しい版に置き換える)。
5. `data` に版の番号とハッシュを返す。`leadTodo` には `notify_human_plan`(人間に Pod パネルで確認するよう伝える)を出す。

## `podctl task schema` と `podctl task add`

```text
podctl task schema
podctl task add --run <実行ID> --file <修正タスクのJSONファイル>
```

`task schema` は `FixTaskInput` について `plan schema` と同じものを返す。

`task add` は:

1. 実行が `executing` 以外ならエラー `invalid_transition`。
2. 形式を検査し、変更範囲が開発依頼の変更範囲に含まれることを検査する。`fixFor.candidateId` が存在し、その成果候補が `verify_failed`、`changes_requested`、`handoff_rejected` のどれかであることを検査する。`fixFor.kind` が `review` なら、`findingIds` がその成果候補の所見に存在することを検査する。
3. キー `f<番号>` を付けて `pending` で追加する。修正タスクは依存先がないため、次の `podctl next` で `ready` になる。
4. `data` にキーを返す。

## `podctl task retry`

```text
podctl task retry --run <実行ID> --task <キー> [--note <担当への注意>] [--continue]
```

1. 実行が `executing` で、タスクが `failed` であること。試行の数が `maxAttemptsPerTask` 未満であること。満たさなければエラー `invalid_transition` または `max_attempts`。
2. 新しい試行を始める(下の「試行の始め方」)。指示書の「前回の試行について」に、前回の終了の理由、検査の問題点、`--note` を入れる。
3. `--continue` を付けると、新しい作業ブランチの起点を前回の試行の作業ブランチの先頭にする。前回の終了の理由が `scope_violation`、`dirty_worktree`、`branch_moved` の場合、または前回のブランチにコミットがない場合は、`--continue` を受け付けない(エラー `continue_not_allowed`)。付けなければ、起点は統合ブランチの先頭。

## `podctl attempt restart`

```text
podctl attempt restart --run <実行ID> --attempt <試行ID>
```

1. 試行が `start_failed` であること。
2. ワークツリーができていなければ作る。Orca の Task が作られていなければ作る。
3. `orca orchestration worker-start --task <Orca の Task ID> --retry-of <現在の Dispatch ID> ...`(Dispatch がなければ `--retry-of` なし)を実行する。Orca が断った場合(回数の上限による停止など)は、エラー `orca_refused` で Orca のエラーをそのまま `details` に入れる。

## `podctl review retry`

```text
podctl review retry --run <実行ID> [--note <担当への注意>]
```

1. 実行が `reviewing` で、統合ブランチの先頭の成果候補が `verified` であること。その成果候補のレビューの試行の数が `maxAttemptsPerTask` 未満であること。
2. 新しいレビューの試行を始め、成果候補を `in_review` にする。

## `podctl attention open` と `podctl attention resolve`

```text
podctl attention open --run <実行ID> --kind question|failure --summary <要約> [--message-id <Orca のメッセージID>] [--attempt <試行ID>]
podctl attention resolve --run <実行ID> --id <判断待ちID> --note <解決の内容>
```

- 統括が開閉できるのは `question` と `failure` だけ。`plan_approval`、`handoff_approval`、`agent_waiting` を指定するとエラー `not_permitted`。
- `open` は判断待ちを作り、ID を返す。プラグインがこれを見て通知を出す。
- `resolve` は判断待ちを閉じる。すでに閉じていれば何もしない(成功を返す)。

## `podctl verify-runner`

```text
podctl verify-runner --run <実行ID> --candidate <成果候補ID>
```

統括は直接使いません。`podctl next` が次のように起動します。

- `child_process.spawn` で、`detached: true`、標準入出力を `ignore` にして起動し、`unref()` する。作業ディレクトリは統合用ワークツリー。
- 起動したらプロセス ID を `run.verifyRunner` に記録する。

`verify-runner` の処理:

1. 成果候補が `verifying` で、統合用ワークツリーの HEAD が成果候補のコミットと一致することを確かめる。一致しなければ成果候補を `verify_failed` にし、`verify` に理由を残して手順 4 へ。
2. 検証コマンドを順に `/bin/sh -c "<コマンド>"` で実行する。標準出力と標準エラーを合わせてログに書く(`verifyLogMaxBytes` を超えたら末尾を残す)。時間制限 `verifyTimeoutSec` を超えたらプロセスグループに SIGTERM、10 秒後に SIGKILL を送り、`timedOut` を true にする。1 つでも失敗したら、残りのコマンドは実行しない。
3. 全コマンドの後、統合用ワークツリーで追跡対象のファイルが変更されていないこと(`git status --porcelain --untracked-files=no` が空)を確かめる。変更されていれば `git checkout -- .` は行わず、成果候補を `verify_failed` にして、理由「検証コマンドが追跡対象のファイルを変更した」を残す。
4. 成果候補を `verified` または `verify_failed` にし、`run.verifyRunner` を null にする。
5. `orca orchestration send --to run:<Run ID> --type status --subject "pod: 検証完了 <成果候補ID>" --body-file <結果の要約> --json` で統括に知らせる。

## `podctl doctor`

```text
podctl doctor
```

次を確かめ、項目ごとの結果を `data.checks` に返す。どれかが失敗なら `ok` は false。

- Node.js が 22 以上
- `git --version` が動く
- `orca status --json` で Orca が動いている
- `orca orchestration run-list --json` が成功する(orchestration が有効)
- `~/.pod` に書き込める、`config.json` が正しい

## エラーコード

| コード | 意味 |
| --- | --- |
| `usage` | 引数の誤り(終了コード 2) |
| `lock_timeout` | ロックを 10 秒で取れなかった(終了コード 3) |
| `config_invalid` | 設定ファイルが正しくない |
| `run_not_found` | 実行がない |
| `run_finished` | 実行がすでに完了または中止している |
| `invalid_transition` | 現在の状態ではその操作ができない |
| `plan_invalid` | 計画が検査に通らない |
| `plan_revision_invalid` | 計画の改訂の制約を満たさない |
| `task_invalid` | 修正タスクが検査に通らない |
| `max_attempts` | 試行の数が上限に達している |
| `continue_not_allowed` | `--continue` を使えない |
| `not_permitted` | 統括には許されない操作 |
| `orca_error` | Orca の CLI がエラーを返した(`details.orca` に Orca の出力) |
| `orca_refused` | Orca が操作を断った |
| `orca_unknown` | Orca の操作の結果が分からない(`details.requestId`) |
| `git_error` | Git の操作に失敗した(`details.stderr`) |
| `stale_decision` | 人間の判断の対象が現在の状態と一致しない(プラグイン向けの関数だけが返す) |

## pod-core の公開関数(プラグイン向け)

プラグインのワーカーは、`podctl` コマンドを経由せず、pod-core の次の関数を直接呼びます。これらは `podctl` コマンドからは呼べません(コマンドを用意しない)。

| 関数 | 処理 |
| --- | --- |
| `createRun(input)` | 実行の作成(R1)。開発依頼の検査、実行 ID の採番、基準コミットの固定、統合用ワークツリーの作成と統括の起動 |
| `decidePlan(runId, version, hash, "approve" \| "reject", reason?)` | 計画の承認・差し戻し(R3〜R5)。判断を記録し、統括にメールを送る |
| `decideHandoff(runId, candidateId, commit, "approve" \| "reject", reason?)` | 成果の承認・差し戻し(R10、R11) |
| `cancelRun(runId, reason?)` | 中止(R12) |
| `forceCancelRun(runId)` | 中止の確定(R14) |
| `relaunchLead(runId)` | 統括の再起動([09-failure-recovery.md](09-failure-recovery.md)) |
| `notifyLead(runId)` | 統括に「`podctl next` を実行してください」というメールを Run に送る(知らせの送り直し) |
| `openAgentWaiting(runId, attemptId, terminalId)` と `resolveAgentWaiting(...)` | 判断待ち `agent_waiting` の開閉 |
| `listRuns()` と `loadRun(runId)` | 表示用の読み取り |

各関数は、記録の前に、対象(計画の版とハッシュ、成果候補とコミット)が現在の状態と一致することを検査します。一致しなければエラー `stale_decision` を返し、パネルは最新の状態を読み直して人間に再確認を求めます。
