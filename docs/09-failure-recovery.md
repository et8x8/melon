# 09. 障害と復旧

## 原則

claude-org-ja の状態の契約と、Orca の orchestration のガイドから、次の原則を採ります。

- **証拠があるときだけ動く。** 沈黙、時間切れ、生存を確認できないこと(`unverifiable`)は、担当が終わった証拠にならない。終了の判断は `worker-show` の結果か `worker_done` だけで行う。
- **自動で直さず、検出して知らせる。** 食い違いを見つけたら判断待ち(`failure`)を開き、人間か統括に判断させる。自動で戻してよいのは、この文書で明示したもの(検証プロセスの 1 回の再起動、`starting` の試行の確定)だけ。
- **消さない。** 失敗しても、ワークツリー、ブランチ、ログ、報告を消さない(REQ-206)。
- **結果が分からない操作を繰り返さない。** Orca の操作の結果が分からないときは、同じ操作を新しく出し直さず、request ID で確かめる。

## 障害ごとの扱い

| # | 起きること | 検出する場所 | 扱い |
| --- | --- | --- | --- |
| F1 | `podctl` コマンドが途中で止まった(統括のツールの時間切れ、強制終了) | 次の `podctl next` | ロックが残っていれば古いロックとして消す([05-data-model.md](05-data-model.md))。反映されなかったイベントは `events.orphan.jsonl` に移す。`starting` の試行は下の「起動の途中で止まった試行」で確定させる |
| F2 | Orca が `runtime_unavailable` を返した | pod-core の `orca` モジュール | 2 秒間隔で最大 5 回まで再試行する。それでも失敗したら `orca_error` |
| F3 | Orca の状態を変える操作の結果が分からない(応答がない、接続が切れた) | pod-core の `orca` モジュール | エラーに含まれる request ID を記録し、`orca_unknown` を返す。次の `podctl next` で `orca orchestration request-show --request <ID> --json` を実行し、`completed` なら同じ操作を `--retry-request <ID>` で出し直して記録された結果を受け取る。`pending` なら次回まで待つ。`absent` なら判断待ち(`failure`)を開く |
| F4 | 担当が `worker_done` を送らずに止まった(Orca の `escalation`) | 統括が受け取るメール、`podctl next` の `worker-show` | `worker-show` が終了・消失を示せば試行を `lost` にする。それ以外(作業中、人間の操作待ち)は何もしない |
| F5 | 担当が権限の確認などで止まっている | プラグイン(`agent.status.changed`) | 判断待ち(`agent_waiting`)を開いて通知する。人間が担当の端末で操作する |
| F6 | 統括のエージェントが終了した、応答しない | 人間(Pod パネルの統括の状態) | 人間が「統括を再起動」を押す(下の「統括の再起動」) |
| F7 | 統括の会話が長くなり、指示を忘れた | 統括自身、人間 | 統括は `podctl lead brief` で指示書を読み直す。状態の正本は Pod のデータにあるため、会話の内容に頼らない。改善しなければ人間が統括を再起動する |
| F8 | Orca を再起動した | 次の `podctl next`、プラグインの起動 | Orca の Run、Task、Dispatch、メールは保存されている前提(事前検証 S6)。端末のハンドルは変わるため、Pod は端末のハンドルを状態の判定に使わない。担当が消えていれば F4 の扱いになる。統括が消えていれば F6 |
| F9 | プラグインのワーカーが再起動した | プラグインの起動 | Pod のデータから索引を作り直す。通知済みの判断待ちは `storage` で覚えているので、二重に通知しない |
| F10 | 人間の判断を記録したが、統括へのメールの送信に失敗した | プラグイン | 判断の記録は取り消さない。Pod パネルに「統括に知らせられませんでした」と出し、「知らせ直す」ボタン(`pod.notifyLead`)を表示する |
| F11 | 検証プロセスが途中で終了した | 次の `podctl next`(`run.verifyRunner.pid` のプロセスがない) | 1 回だけ検証プロセスを起動し直す(イベント `verify.restarted`)。2 回目も途中で終了したら、成果候補を `verify_failed`(理由「検証プロセスが途中で終了した」)にする |
| F12 | 検証プロセスが統括へのメールの送信に失敗した | 検証プロセス | 5 秒間隔で 3 回まで送り直す。それでも失敗したら判断待ち(`failure`、要約「統括に検証の完了を知らせられませんでした」)を開く。プラグインがそれを表示し、人間が「知らせ直す」を押す |
| F13 | 同じ `worker_done` が 2 回届いた、古い試行の `worker_done` が遅れて届いた | `podctl next` | Dispatch ID が試行の現在の Dispatch ID と一致する最初の 1 通だけを使う。それ以外はイベント `report.duplicate` または `report.stale` を記録するだけ(REQ-202) |
| F14 | 人間が古い表示のまま承認した(その間に計画が改訂された、など) | pod-core の `decide...` 関数 | 対象(版とハッシュ、成果候補とコミット)が一致しなければ `stale_decision` を返し、記録しない |
| F15 | マージが競合以外の理由で失敗した | `podctl next` の統合 | `git rev-parse -q --verify MERGE_HEAD` でマージの途中なら `git merge --abort` を実行する。試行は `running` のままにし、判断待ち(`failure`)を開いて、`leadTodo` に `integration_dirty` を出す |
| F16 | 人間が統合ブランチを動かした、統合用ワークツリーで変更した | `podctl next` の手順 2、統合の手順 1 | 判断待ち(`failure`)を開き、`leadTodo` に `integration_moved` または `integration_dirty` を出す。Pod は戻さない |
| F17 | 人間がワークツリーを消した | プラグイン(`workspace.removed`)、`podctl next` | 作業用ワークツリーなら、担当は Orca によって終了する前提で、F4 の扱いになる。統合用ワークツリーなら、実行を続けられないため判断待ち(`failure`)を開く。人間は実行を中止する |
| F18 | 中止で担当の停止を確認できない(`stop_unknown`) | `podctl next` の手順 4 | 判断待ち(`failure`)を開き、`leadTodo` に `cancel_unconfirmed` を出す。人間は担当の端末を確かめ、Pod パネルで「中止を確定」を押す。統括の次の `podctl next` が `worker-abandon` を実行する |
| F19 | ロックが 10 秒で取れない | すべての更新 | `lock_timeout`(終了コード 3)を返す。統括は数秒待ってから同じコマンドを実行し直してよい(更新は行われていないため) |

## 起動の途中で止まった試行

試行の起動は「記録 → ワークツリーの作成 → Orca の Task の作成 → 担当の起動 → 記録」の順に進みます([06-podctl-cli.md](06-podctl-cli.md) の「試行の始め方」)。途中で `podctl` コマンドが止まると、試行が `starting` のまま残ります。

試行の記録には、起動を始めた `podctl` コマンドのプロセス ID(`startingPid`)も残します。`podctl next` は、`starting` の試行のうち、`startingPid` のプロセスが存在しないものについて、次の順で確定させます。

```mermaid
flowchart TD
  S([starting の試行]) --> P{pendingRequestId がある}
  P -- はい --> RS[request-show で確かめる]
  RS -- completed --> RR[--retry-request で出し直し、結果を記録] --> RUN([running])
  RS -- pending --> WAIT([そのまま。次回確かめる])
  RS -- absent --> FAIL1([判断待ち failure を開く])
  P -- いいえ --> W{作業ブランチがある}
  W -- いいえ --> SF([start_failed])
  W -- はい --> WT[ワークツリーのパスを orca worktree show で取って記録]
  WT --> T{orcaTaskId がある}
  T -- いいえ --> TL[task-list で タイトルが 実行ID と試行ID のものを探す]
  TL -- 見つからない --> SF
  TL -- 見つかった --> TR[Orca の Task ID を記録]
  TR --> D
  T -- はい --> D{worker-list にこの Task の Dispatch がある}
  D -- いいえ --> SF
  D -- はい --> DR[Dispatch ID を記録] --> RUN
```

`start_failed` になった試行は、統括が `podctl attempt restart` で続きから起動し直します(作れているワークツリーと Orca の Task は再利用する)。

この手順のために、[05-data-model.md](05-data-model.md) の `Attempt` 型に `startingPid: number | null` を持たせます。

## 統括の再起動

人間が Pod パネルで「統括を再起動」を押すと、プラグインのワーカーは pod-core の `relaunchLead` を呼びます。

1. 統合用ワークツリーで動いている統括のエージェントがいれば(`agents.list`)、パネルで「動いている統括があります。再起動すると、古い統括には Run のメールが届かなくなります」と確認する(確認はパネルの 2 段階の操作で行う)。古い統括の端末は閉じない。
2. 統括の指示書に「再開の注記」を付けたものを作る。注記は「あなたは途中から引き継いだ統括です。`podctl lead attach` の後、`podctl status --full` で状況を把握し、`podctl next` から再開してください」。
3. `orca agent launch --agent <統括のエージェント> --worktree path:<統合用ワークツリー> --prompt <指示書> [--model <モデル> [--effort <強さ>]] --json` で起動し、`run.lead.launches` に記録する。
4. 新しい統括は `podctl lead attach` で `orca orchestration run-use` を実行し、Run を自分の端末に結び付け直す。

古い統括が残っている間の挙動(メールがどちらに届くか)は事前検証 S8 で確かめます。

## 再起動後の確認の手順(人間向け)

Orca や PC を再起動したあと、人間は次の順で状況を確かめます。この手順は Pod パネルの実行の詳細にも表示します。

1. Pod パネルで実行を選び、状態と判断待ちを確かめる。
2. 統括の状態が「なし」なら、「統括を再起動」を押す。
3. 統括のチャットで、統括が `podctl next` を実行し、動いている担当を確認するのを待つ。消えた担当は失敗として扱われ、統括がやり直すか相談してくる。
