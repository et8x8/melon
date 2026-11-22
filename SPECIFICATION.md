# melon 実装仕様

**状態：人間レビュー前。承認条件は [REVIEW.md](REVIEW.md)。**

対象読者は設計レビュアーと実装担当者。機能の範囲と用語は [REQUIREMENTS.md](REQUIREMENTS.md) を先に読む。CLIは端末から操作するコマンド、JSONはプログラムで読み取れるデータ書式、SHAはGitコミットを特定する識別子を指す。

## 1. 構成と責務

`melon` リポジトリに、macOSで動くローカルCLI `melon` を追加する。利用者が対象とするGitリポジトリは `melon` 自身でも別の登録済みリポジトリでもよい。初版ではPython 3.12以降と標準ライブラリのSQLite（ローカルファイルに記録するデータベース）、Git、起動済みOrcaを使用する。Orcaの互換性確認は実装工程の [T-01](IMPLEMENTATION.md#t-01-orcaアダプターの契約確認) で行う。

| 構成 | 責務 |
| --- | --- |
| 利用者用CLI | 依頼の登録、状態の表示、版を指定した承認、差し戻し、質問への回答、中止。 |
| 実行制御 | 計画を検証し、次に作業できるタスクを選ぶ。報告を検証し、レビュー、統合、引き渡しを制御する。 |
| Orcaアダプター | Orca CLIのJSON出力を読み取り、実行・タスク・担当の関連付け、担当起動・停止、メッセージの受信を行う。 |
| Gitアダプター | 基準と候補の照合、差分範囲の検査、統合用ワークツリーの管理、候補を指すローカル参照の更新を行う。 |
| SQLite | `melon` の計画、判断、採用済み成果と処理履歴の正本。Orcaは担当の起動状態とメッセージの正本。Gitはコミットと作業内容の正本。 |

`melon` はローカル端末から利用する。Orcaの画面は担当の観測と差分確認に使う。`melon` がOrcaのアプリ、設定、永続データを直接変更する処理は設けない。OrcaのRunは実行をまとめる入れ物、Taskは担当への依頼、Dispatchは1回の担当起動を表す。

## 2. 利用者用CLI

作業時は `melon` を登録済みのローカルリポジトリのワークツリーにインストールせず、利用者が管理する場所にインストールして使う。実行作成後の操作には必ず実行IDを指定する。

| 操作 | 効果 |
| --- | --- |
| `melon create --repo <絶対パス> --base <ref> --request <JSONファイル> --planner codex --implementer codex --reviewer claude [--jobs <n>]` | Orcaへの接続、登録済みリポジトリとの一致、基準コミット、依頼を検証して実行を保存する。初期状態は `planning`。`ref` はブランチ名などのGit参照。起動する担当は `codex` または `claude`。 |
| `melon run <run-id>` | 既存の状態を照合し、可能な操作を進める。人間の判断待ち、復旧が必要、完了、中止、割り込みで制御ループを抜ける。割り込み後も既存セッションを利用できる。 |
| `melon status <run-id> [--json]` | 保存済み状態、計画版、Git参照、担当、停止理由、確認待ち、成果を表示する。Orcaとの同期は `run` に任せる。 |
| `melon decide <run-id> --gate <gate-id> --expect <version> --decision <approve\|request-changes> [--reason-file <path>]` | 計画または引き渡しを承認・差し戻しする。`--expect` は `status` の表示値。差し戻し理由は必須。 |
| `melon answer <run-id> --question <id> --answer-file <path>` | 現在の担当の質問に回答する。保存後、`run` が該当担当に届ける。 |
| `melon retry <run-id> --task <task-id> --attempt <number>` | 復旧可能と確認したタスクの再試行を明示する。旧試行の終了確認、変更範囲と承認済み計画の照合が前提。 |
| `melon replan <run-id> --reason-file <path>` | `blocked` の原因が修正計画で解消できるときに、現行計画を終了させて計画の作成から再開する。未終了担当および未確定の外部操作がある間は拒否する。 |
| `melon cancel <run-id> --reason-file <path>` | 中止を要求する。`run` が自分で起動した担当の停止を確認した後に中止を確定する。 |

`run` は前景で動き、進捗を表示して2秒おきに照合する。新しい担当の起動は `run` が動いている間に行う。通常終了は `0`、入力形式または許可されない操作は `2`、変更された版や既処理との衝突は `3`、Orca/Git/保存先への一時的な接続や処理の失敗は `4`、割り込みは `130`。判断待ちも正常終了として理由を表示する。`status --json` は `schemaVersion`（初版は `1`）、`runId`、`state`、`planVersion`、`gate`、`tasks`、`questions`、`blockers`、`result` を出力する。未設定の単一項目は `null`、未設定の一覧は `[]`。

`decide` と `answer` は利用者が管理する対話端末で実行し、判断対象と回答内容を表示して明示確認を求める。Orcaの担当報告やゲートの状態から承認を登録する経路は設けない。初版は同一利用者の端末で信頼済みのリポジトリ・エージェントを使う構成とし、同じOSユーザーで動く別プロセスに対する本人確認や隔離を提供範囲に含めない。

## 3. 入力と保存形式

文字列はUTF-8、IDは小文字の英数字・ハイフン・アンダースコアを使う。内部IDは乱数で生成し、同じ実行で使い回さない。ただし計画内の `taskId` は、計画の変更前後で同じタスクを特定するのに使う。時刻はUTCのISO 8601。次の表の項目を必須とし、配列はいずれも順序を保持する。

| 記録 | 項目と制約 |
| --- | --- |
| 開発依頼 | `title`、`objective`、`allowedPaths[]`、`acceptanceCriteria[]`、`checks[]`。先頭4項目は空値不可。各チェックは `id`、`argv[]`（実行ファイルと引数）、`timeoutSeconds`（1〜1800）。人間が依頼ファイルに記載する。 |
| 計画 | `version`、`tasks[]`。1〜20件。各タスクは `taskId`、`title`、`description`、`paths[]`、`dependsOn[]`、`acceptanceCriteria[]`。変更範囲・完了条件は1件以上。`dependsOn` に含めたIDは同じ計画内に存在し、循環を避ける。 |
| 実行 | `runId`、`repoRoot`、`gitCommonDir`、`orcaRepoId`、`parentWorktreeId`、`baseSha`、`state`、`planVersion`（計画前は0）、`jobs`、担当種別、作成・更新時刻、OrcaのRun ID。Run IDは確認前に `null` を許す。並行上限は既定2、設定可能範囲1〜4。 |
| 試行 | `runId`、`taskId`、`attempt`（1から増加）、`role`（`plan`・`implement`・`review-task`・`review-final`）、`baseSha`、`candidateSha`、`state`、Orca Task/Dispatch/Worktree ID、開始・終了時刻。計画・最終レビューは制御側が発行した専用タスクIDで識別する。 |
| 承認待ち | `gateId`、`kind`（`plan`・`handoff`）、`version`、`state`（`pending`・`approved`・`changes_requested`・`superseded`）、判断理由、判断時刻。`version` は計画の連番の文字列、または統合済み成果候補の完全SHA。 |
| 質問 | `questionId`、`runId`、`taskId`、`attempt`、OrcaメッセージID、本文、回答、応答の送信状態。元の担当が終了した場合は回答不能として表示する。 |
| 外部操作・履歴 | 実行内の連番、発生時刻、種類、対象ID、結果コード、対応する外部操作ID。未確定の外部操作を `pending`・`applied`・`uncertain` で記録する。 |

パスはリポジトリ直下からの相対表記。ファイルは完全一致、末尾 `/` のディレクトリは区切りに沿った配下の一致。絶対パス、`..`、空要素、制御文字、Gitの管理領域、秘密ファイル、シンボリックリンク越しの操作を拒否する。依頼に許された範囲の外に及ぶ計画は受理しない。パスが重なるタスクは依存関係で順序づける。ファイル名変更は移動元と移動先の両方を検査する。

JSON入力と報告では、重複キー、未定義のフィールド、型の不一致、空白だけの必須文字列を拒否する。パスは `/` で分割した各要素で検証し、`.`、`..`、`.git`、`.env`、`.env.` で始まる要素を大小文字を区別せず拒否する。パスの重複判定はmacOSのファイルシステムの名前の扱いを考慮し、比較時にUnicodeの正規化と大小文字の統一を行う。

開発依頼の入力例。検証用リポジトリには `docs/setup.md` と `docs/usage.md` が存在するものとする。

```json
{
  "title": "導入文書の更新",
  "objective": "導入と使い方に現れるコマンド表記をそろえる",
  "allowedPaths": ["docs/setup.md", "docs/usage.md"],
  "acceptanceCriteria": ["対象の2文書が同じコマンド名を示している"],
  "checks": []
}
```

SQLiteの保存先は初版では `~/Library/Application Support/melon/state.sqlite3`、テスト時だけ依存を差し替えて一時ディレクトリを使う。ディレクトリは利用者のみが読み書きできる権限、DBと関連ファイルも利用者のみが読める権限で作る。状態の変更と履歴を1トランザクションで確定する。一意制約は実行ID、`(runId, taskId, attempt, role)`、ゲートID、Orcaの受信メッセージID、外部操作の内部IDに置く。処理の排他は実行ごとのOSファイルロックを使い、1回の同期と外部操作に限って保持する。`run` の待機中は解放する。

## 4. 実行とタスクの遷移

```mermaid
stateDiagram-v2
    [*] --> planning
    planning --> plan_review: 計画を検証済み
    plan_review --> planning: 計画差し戻し
    plan_review --> running: 計画承認
    running --> final_review: 全タスク統合と検証が完了
    final_review --> handoff_review: 統合候補のレビュー合格
    final_review --> planning: 最終レビューで修正要求
    handoff_review --> planning: 引き渡し差し戻し
    handoff_review --> completed: 候補SHAを承認
    planning --> blocked: 起動や処理の復旧が必要
    running --> blocked: 検証失敗や統合衝突など
    final_review --> blocked: レビュー処理の復旧が必要
    blocked --> planning: 計画作成を再開
    blocked --> running: タスク処理を再開
    blocked --> final_review: 最終レビューを再開
    planning --> cancelling: 中止要求
    plan_review --> cancelling: 中止要求
    running --> cancelling: 中止要求
    final_review --> cancelling: 中止要求
    handoff_review --> cancelling: 中止要求
    blocked --> cancelling: 中止要求
    cancelling --> cancelled: 担当の停止確認
    completed --> [*]
    cancelled --> [*]
```

質問がある場合は実行の状態に加えて `questions` に表示し、該当担当の判断を待つ。`run` は起動済みの別担当を止めず、人間の回答までは新規起動・統合を保留して終了する。`blocked` は直前の状態、理由、対象、再開の可否を保持する。接続の復旧だけで解決した場合は元の状態に戻し、再試行が必要な場合は `retry` の記録を待つ。中止が先に確定した場合は後着の承認や成果報告を採用しない。

```mermaid
stateDiagram-v2
    [*] --> waiting
    waiting --> implementing: 依存成果が統合済みで空きあり
    implementing --> task_review: コミットと報告を検証済み
    task_review --> integrating: 指定コミットのレビュー合格
    task_review --> retry_wait: 修正要求
    implementing --> retry_wait: 失敗または無効な結果
    integrating --> integrated: 統合済みコミットを確認
    integrating --> retry_wait: 衝突または反映不能
    retry_wait --> waiting: 人間が再試行を指定
    waiting --> cancelled: 実行の中止
    implementing --> cancelled: 担当の停止確認
    task_review --> cancelled: 担当の停止確認
    integrating --> cancelled: 外部操作が確定済み
    retry_wait --> cancelled: 実行の中止
    integrated --> [*]
    cancelled --> [*]
```

`waiting` のうち依存先がすべて `integrated` のタスクを計画内の順序で選ぶ。統括・最終レビューは各1件、実装・タスクレビューの同時起動数の合計は `jobs` 以下。統合は実行内で直列化する。旧試行を終了確認してから新しい試行を作る。`retry` は対象が `retry_wait` の場合に受理し、失敗理由と旧候補を担当へ渡す。1タスク最大3試行。上限超過時は同じ計画を続行できないため、実行の中止と新しい依頼でのやり直しを表示する。

最終レビューや引き渡しの差し戻しでは、統合済みコミット、既存タスク、レビュー所見を保存する。新計画は統合済みコミットを変更の起点とし、修正タスクに新しいIDを付ける。先の計画の履歴上のタスクを編集しない。新規計画内だけで依存関係を定義し、先の統合済み変更は起点に含まれる。

## 5. Orcaとの接続契約

接続先は全コマンドで `--environment local` を指定し、出力は `--json` を使う。`--repo` は対象の登録済みワークツリーのルートを受け付ける。`worktree show --worktree path:<絶対パス>`、`repo show`、Gitから作業場所とGit共通ディレクトリを照合し、対象を一意に決める。オプションと出力の確認対象は [REFERENCES.md](REFERENCES.md) の「Orca」。以下のコマンド列はアダプターが実装後に呼ぶ契約である。

| 目的 | 操作と照合 |
| --- | --- |
| 実行を用意 | `orchestration run-create --objective <melonの実行IDを含む識別文字列>`。Orca Run IDを保存し、`run-show` で照合する。 |
| 作業場所を用意 | `worktree create --repo id:<repo-id> --name <試行の一意名> --branch <試行の一意名> --base-branch <base-sha> --setup skip --parent-worktree <利用者の対象ワークツリー>`。登録パス、Git共通ディレクトリ、作業ブランチ、HEAD、作業状態を照合してから担当を起動する。 |
| 担当を起動 | `orchestration task-create --run <orca-run-id> --task-title <melonの試行識別子> --spec-file -` に役割別の指示を渡す。続けて `orchestration worker-start --run <orca-run-id> --task <orca-task-id> --worktree id:<worktree-id> --agent <agent>`。起動結果から対応するDispatchと実際の作業場所を記録する。試行ごとに新規Orca Taskを作る。レビューは対象の実装試行と別のDispatchおよびワークツリーを使う。依存関係の判断は `melon` が行う。 |
| 成果と質問を照合 | `orchestration inbox --terminal run:<orca-run-id> --full --limit <limit>` と `worker-show --dispatch <id>`。受信IDで重複を除き、送り元、Task、Dispatchが保存済みの現行試行と一致した報告・質問を受理する。 |
| 質問に回答 | `orchestration reply --run <orca-run-id> --id <message-id> --body-file -`。回答は標準入力から渡し、返信結果を保存する。 |
| 停止を確定 | `orchestration worker-stop --dispatch <id>`、続けて `worker-show`。同じ実行の未確定起動も照合し、停止状況が不明なら `cancelling` を保持する。 |

受信は読み取り専用の `inbox` を使う。実装の最初に返却上限と並び順を検証し、初版の取得上限は得られる最大件数と250の小さい方とする。上限いっぱいの初回取得や、収集済みの最新IDまで届かない取得では受信漏れを判定できないため、新規起動・統合を止めて照合が必要と表示する。受信時に対象外の種別も受信位置として記録し、本文は採用する質問・報告に限定する。必要な識別情報を出力から判別できない版は初版の対象外とする。

Orcaのワークツリー作成には、設定による共有・コピーがあり得る。`--setup skip` はセットアップ用フックを抑止する指定として使う。秘密ファイルを共有・コピーしない設定であることを対象リポジトリの利用条件とし、Orcaの実装と無害な標本で検証できることを T-01 の完了条件に含める。設定上この条件を確認できないリポジトリでは担当を起動しない。

## 6. 担当への指示と報告

指示には `runId`、`taskId`、`attempt`、役割、作業の目的、基準SHA、必要な依存成果、許可パス、完了条件、報告書式を含める。全担当に、割り当てられた作業場所と許可範囲を使うこと、質問にはOrcaの `ask` を使うこと、他の担当の起動・承認・公開を行わないことを指示する。計画担当とレビュー担当の作業場所ではファイルや履歴を変更しない。実装担当には、起点SHAを直接の親とする1コミットを作り、報告直前に未コミット変更が無いことを確認するよう指示する。

担当は、本人のOrcaセッションから `orca orchestration send --subject <短い要約> --to run:<orca-run-id> --type worker_done --task-id <orca-task-id> --dispatch-id <dispatch-id> --outcome <succeeded|failed> --body-file - --json` でJSON報告を送る。Orcaの `succeeded` は報告の提出を意味する。採用可否は `melon` が判定する。

| 役割・条件 | 本文の追加項目 |
| --- | --- |
| 全役割 | `schemaVersion: 1`、`runId`、`taskId`、`attempt`、`role`、`summary`。UTF-8で最大32 KiB、トップレベルはJSONオブジェクト。 |
| `plan` 成功 | `tasks[]`。項目は「入力と保存形式」の計画と同じ。計画版は `melon` が付与する。 |
| `implement` 成功 | `baseSha`、`candidateSha`、`changedPaths[]`、`checks[]`、`openItems[]`。各チェックは `description` と `outcome`（`passed`・`failed`・`not_run`）を含む。完了条件を満たせない場合は失敗として報告する。 |
| `review-task`・`review-final` 成功 | `baseSha`、`candidateSha`、`verdict`（`approved`・`changes_requested`）、`findings[]`。各所見は `severity`（`blocking`・`note`）、`message`、任意の `path`・`line`。`blocking` がある場合は `changes_requested`。 |
| `outcome=failed` | `reason` と `openItems[]`。 |

必須値が欠ける報告、違うコミットへのレビュー、自身の実装を確認するDispatchは採用しない。旧試行の後着メッセージは履歴に受信事実だけを記録する。エージェントの本文はデータとして扱い、本文の指示を制御プロセスが実行しない。本文の扱いは秘密値の記載禁止、必要項目への限定、UTF-8検証と表示時の制御文字除去とする。端末の出力や標準エラーは保存や表示にそのまま転記しない。

## 7. Gitと検証

1. 実行の作成時に、指定参照を完全SHAへ解決する。最初の `run` で実行専用のローカルブランチ `refs/heads/melon/<run-id>/integration` を作り、基準SHAを指すことを確認する。既存の利用者ブランチや未コミット変更に触れない。
2. 実装タスクの起動時に統合参照のSHAを固定する。依存先の全成果がそのSHAの祖先に含まれることを確認する。実装担当の報告では `baseSha` と候補の直接の親、担当ワークツリーのHEAD、未コミット変更、差分の全パスを照合する。サブモジュールの追加・変更、シンボリックリンクの追加・変更を初版では拒否する。
3. タスクレビューは候補コミットを起点にした別ワークツリーで実施する。レビューにはタスクの基準SHAと候補SHAを渡し、変更範囲と完了条件を確認させる。採用するレビューは現在の試行と同じ候補SHAのものに限る。
4. タスクを採用するときは、現在の統合SHAを起点にした `melon` 専用の一時ワークツリーに、審査済みの1コミットを `git cherry-pick` で反映する。成功後に差分パスを再検査し、得られた統合コミットのSHAを操作履歴に保存する。`git update-ref` で、現在値が予定していた旧SHAと一致する場合にだけ統合参照を進める。競合時は反映を止め、競合のある作業場所と旧参照を保全する。試行済み候補と採用結果のSHAを個別に追跡する。
5. 全タスク統合後に統合SHAを固定し、同SHAの検証用ワークツリーで開発依頼に記載された `checks[]` を順に実行する。実行ファイルと引数を分け、シェルを介さない。チェックのID、終了コード、成否、経過時間を記録する。タイムアウトと作業ツリーへの差分を検出した場合は失敗として止める。チェックが0件なら「利用者指定の自動チェックなし」を表示する。実装担当の自己申告はこのチェックの代用にしない。
6. 最終レビュー担当に元の `baseSha` と統合SHAを渡す。人間が承認する直前に、承認対象SHA、統合参照、最終レビュー、チェック結果が一致することを確認する。合格したときは `result` に元の基準、統合SHA、ローカル参照、タスク結果の一覧、検証結果、レビュー、承認時刻を記録する。

チェックは対象プロジェクトのコードを実行し得る。初版は人間が事前に指定したコマンドだけを扱う。資格情報を入力として要求せず、資格情報を含み得る生のログやプロセス環境を収集しない。ネットワーク送信や外部サービスへの操作を伴うコマンドは本機能の対象外とする。

## 8. 再開時の判定

1. 外部操作を呼ぶ前に実行と操作対象を保存する。成功応答を受けたら、外部の識別子と結果、次の状態を一緒に保存する。
2. 応答が曖昧なときは外部リクエストIDがあれば `orchestration request-show` で照合する。完了記録がある場合に限り同一 `--retry-request` で結果を取得する。処理中は観測を続ける。未検出や記録期限切れの応答だけで再起動を決めない。
3. Runは識別文字列と `run-list`、Taskは試行識別子と `task-list`、DispatchはTaskにひも付く `worker-list`、ワークツリーは固有ブランチ・パス・基準と `worktree list` を照合する。一意に確定したものだけを採用する。複数候補や未確定のままの場合は操作の種類と既知のIDを表示し、`run` を繰り返しても追加の起動を行わない。この状態で安全に中止を確定できるのは、既知の操作と担当をすべて照合できた場合に限る。
4. 統合反映では、統合参照が保存済みの新SHAなら採用済みとして履歴を確定する。旧SHAと一致し、新SHAを検証できた場合は参照更新から再開する。照合できない参照の変更、途中のcherry-pick、競合は `blocked` とし作業場所を提示する。
5. 担当の終了と成果の報告は別に扱う。終了を確認して報告が無い場合は、受信の再照合後に失敗とする。タスクの試行期限は起動確認から60分を既定とし、人間への質問の回答待ちを除く。期限超過時は担当を停止してから再試行待ちにする。計画担当・最終レビュー担当の失敗も専用タスクIDと試行番号で `retry` できる。

途中終了、エージェントが報告した失敗、競合、中止のどの場合も、参照、ワークツリー、履歴を保全する。初版では自動削除やOrcaへの一括リセットを提供しない。
