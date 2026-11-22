# 02. アーキテクチャ

## 方針

- **判断は AI、進行の規則はコード。** タスクへの分解、質問への回答、修正内容の決定のように文脈の理解が必要な仕事は統括(AI)が行う。状態遷移の可否、変更範囲の検査、マージ、検証の実行、割り当ての順番のように規則で決まる仕事は `podctl` コマンドが行う。統括は `podctl` コマンドを通してしか状態を変えない。
- **起動・監視・メールは Orca に任せる。** エージェントの起動、生存の確認、エージェント間のメール、エージェントを起こす仕組みは Orca の orchestration 機能を使い、自作しない。claude-org-ja の Dispatcher に当たる役割は置かない。
- **人間の判断は画面のボタンから。** 承認・差し戻し・中止はプラグインのパネルから記録し、エージェントは記録できない(REQ-201)。
- **正本は 1 か所。** Pod の状態の正本は `~/.pod` ディレクトリの JSON ファイル。Orca の Run や Task の状態は参照するが、正本にはしない。食い違いは `podctl` コマンドが検出して報告する。

## 構成要素

```mermaid
flowchart LR
  Human([人間])
  subgraph Orca["Orca デスクトップアプリ"]
    Panel["Pod パネル<br/>(components パネル)"]
    PW["Pod プラグインのワーカー<br/>(Node.js)"]
    Orch["Orca orchestration<br/>Run / Task / Dispatch / メール"]
    WT["Orca 管理のワークツリーと<br/>エージェントの端末"]
  end
  Lead["統括エージェント"]
  Impl["実装担当エージェント(複数)"]
  Rev["レビュー担当エージェント"]
  Podctl["podctl コマンド"]
  Core["pod-core ライブラリ<br/>(状態遷移・検査・Git・Orca 接続)"]
  Store[("~/.pod<br/>Pod のデータ")]
  Git[("対象リポジトリ<br/>(Git)")]

  Human -- 依頼・承認・中止 --> Panel
  Human -- 質問への回答 --> Lead
  Panel -- plugin.request --> PW
  PW --> Core
  Podctl --> Core
  Lead -- 実行 --> Podctl
  Core --> Store
  Core -- orca CLI --> Orch
  Core -- orca CLI --> WT
  Core -- git CLI --> Git
  Orch -- メールで起こす --> Lead
  Impl -- ask / worker_done --> Orch
  Rev -- worker_done --> Orch
  Impl -- commit --> Git
  PW -- agent.tool.before フック --> Impl
```

| 構成要素 | 種類 | 責務 |
| --- | --- | --- |
| pod-core ライブラリ | TypeScript のモジュール群 | 状態の読み書き、状態遷移の検査、計画の検査、試行の結果の検査、Git の操作、Orca CLI の呼び出し。`podctl` コマンドとプラグインのワーカーの両方が使う。 |
| `podctl` コマンド | Node.js の CLI | 統括が使う操作の入口。pod-core を呼ぶだけの薄い層。出力は JSON。人間の判断を記録する機能は持たない。 |
| Pod プラグイン | Orca プラグイン(`trusted-worker`) | Pod パネルの表示、人間の判断の記録、統括の起動、通知とステータスバー、エージェントの禁止操作の拒否(フック)。 |
| 統括 | AI エージェント(Orca の coordinator) | 計画の作成と提出、質問への回答と人間への取り次ぎ、修正タスクの追加、異常時の判断。`podctl next` コマンドで進行を進める。 |
| 実装担当 | AI エージェント(Orca の supervised worker) | 1 件の試行の実装、検証、作業ブランチへの commit、報告。 |
| レビュー担当 | AI エージェント(Orca の supervised worker) | 成果候補のレビューと所見の報告。 |
| Pod のデータ | ファイル(`~/.pod`) | 実行・計画・タスク・試行・成果候補・判断・イベントの記録。形式は [05-data-model.md](05-data-model.md)。 |

## Orca と Pod の対応

| Pod | Orca | 補足 |
| --- | --- | --- |
| 実行 | Run(1 対 1) | 統括が `podctl lead attach` コマンドで Run を作り、統括の端末に結び付ける。Run の objective は `pod:<実行ID> <目的の先頭 60 文字>`。 |
| タスク | 対応なし | 依存関係と割り当ての順番は Pod が管理する。Orca の Task の依存関係(`--deps`)は使わない。 |
| 試行 | Task(1 対 1)と、その Dispatch | 試行を始めるたびに Orca の Task を 1 件作る。やり直しの試行は、前の試行の Task を `--parent` に指定する。起動に失敗して同じ試行を起動し直すときだけ、同じ Task に `--retry-of` で新しい Dispatch を作る。 |
| 統括 | coordinator | Run を作った端末のエージェント。 |
| 実装担当、レビュー担当 | supervised worker | `orca orchestration worker-start` コマンドで起動する。 |
| 人間の判断の知らせ | Run のメール(`send --to run:<Run ID>`) | プラグインのワーカーが送る。Orca が統括を起こす。 |
| 検証の完了の知らせ | Run のメール | 検証を実行する `podctl` コマンドのバックグラウンドプロセスが送る。 |

試行ごとに Orca の Task を作る理由: Orca では `--task` を指定して起動すると、Task を作ったときの spec がそのまま担当への指示になり、あとから変えられない。やり直しの試行には「前回の失敗理由」を含む別の指示書が必要なので、試行ごとに Task を分ける。この結果、Orca の「同じ Task で 3 回起動に失敗すると止まる」仕組みは、起動の失敗にだけ働く。作業のやり直しの回数は Pod の設定 `maxAttemptsPerTask`(既定 3)で制限する。

## 配置

| もの | 場所 |
| --- | --- |
| 統括 | 統合用ワークツリー(実行ごとに 1 つ)。統括はファイルを編集しない。 |
| 実装担当 | 試行ごとの作業用ワークツリー。統合用ワークツリーの子として Orca に登録する。 |
| レビュー担当 | 成果候補ごとのレビュー用ワークツリー。統合用ワークツリーの子として Orca に登録する。 |
| `podctl` コマンドの本体 | プラグインのフォルダーの `dist/podctl.mjs` ファイル |
| `podctl` コマンドの起動スクリプト | `~/.pod/bin/podctl`。プラグインのワーカーが起動時に書き出す。中身は `exec node "<プラグインのフォルダー>/dist/podctl.mjs" "$@"`。指示書ではこのパスを絶対パスで書く。 |

ワークツリー、ブランチの名前と作り方は [08-git-workflow.md](08-git-workflow.md) にあります。

## 統括の進め方

統括の仕事は「起こされたら `podctl next` コマンドを実行し、出力の `leadTodo` に従い、ターンを終える」の繰り返しです。`podctl next` コマンドは、その時点で規則から決まることをすべて行います(報告の検査とマージ、割り当て、成果候補の作成、レビューの開始など)。AI の判断が必要なことだけを `leadTodo` として返します。詳細は [06-podctl-cli.md](06-podctl-cli.md) の `podctl next` コマンドにあります。

統括を起こすのは Orca です。次のメールが Run に届くと、Orca は統括を起こします。

- 担当の `worker_done`(完了報告)
- 担当の `question`(`ask` による質問)
- Orca の `escalation`(担当が報告せずに止まった、終了した、見失った)
- プラグインからの知らせ(人間の判断、中止の要求)
- 検証プロセスからの知らせ(検証の完了)

統括は、Orca の指示どおりポーリングやメールを監視するスクリプトを使いません。

## 全体の流れ(正常系)

```mermaid
sequenceDiagram
  autonumber
  actor H as 人間
  participant P as Pod パネルとワーカー
  participant L as 統括
  participant C as podctl / pod-core
  participant O as Orca
  participant I as 実装担当
  participant R as レビュー担当

  H->>P: 開発依頼を入力して作成
  P->>C: 実行を作成(基準コミットを固定)
  C->>O: 統合用ワークツリーを作り、統括を起動
  O-->>L: 起動(指示書)
  L->>C: podctl lead attach
  C->>O: Run を作成して統括に結び付ける
  L->>C: podctl plan submit
  C-->>P: 状態: 計画の承認待ち
  P-->>H: 通知
  H->>P: 計画を承認
  P->>C: 判断を記録、状態: 実行中
  P->>O: Run にメール(計画の承認)
  O-->>L: 起こす
  L->>C: podctl next
  C->>O: 試行ごとに Task、ワークツリーを作り、担当を起動
  O-->>I: 起動(指示書)
  I->>I: 実装、検証、commit
  I->>O: worker_done(報告)
  O-->>L: 起こす
  L->>C: podctl next
  C->>C: 報告と Git の状態を検査し、統合ブランチへマージ
  Note over C: 全タスクが統合済みになると<br/>検証をバックグラウンドで開始
  C->>O: 検証の完了を Run にメール
  O-->>L: 起こす
  L->>C: podctl next
  C->>O: レビュー用ワークツリーを作り、レビュー担当を起動
  O-->>R: 起動(指示書)
  R->>O: worker_done(所見)
  O-->>L: 起こす
  L->>C: podctl next
  C-->>P: 状態: 成果の承認待ち
  P-->>H: 通知
  H->>P: 差分・検証結果・所見を確認して承認
  P->>C: 判断を記録、状態: 完了
  P->>O: Run にメール(完了)
  O-->>L: 起こす(統括は終了を確認して止まる)
```

## 質問の流れ

```mermaid
sequenceDiagram
  autonumber
  actor H as 人間
  participant P as Pod パネル
  participant L as 統括
  participant C as podctl
  participant O as Orca
  participant I as 実装担当

  I->>O: ask(質問)して、ターンを終える
  O-->>L: 起こす(question)
  alt 開発依頼と計画から答えられる
    L->>O: orca orchestration reply
  else 人間の判断が必要
    L->>C: podctl attention open --kind question
    C-->>P: 判断待ちを表示、通知
    L-->>H: 統括のチャットで質問を提示
    H->>L: 統括のチャットで回答
    L->>O: orca orchestration reply
    L->>C: podctl attention resolve
  end
  O-->>I: 回答を届けて起こす
```

質問への回答は、承認ではないため、統括のチャットで受け取ってよい。ただし回答が開発依頼の変更範囲や完了条件を変える内容なら、統括は計画の改訂([04-state-machines.md](04-state-machines.md))として扱う。

## Orca の仕様への依存の閉じ込め

Orca の CLI の呼び出しは、pod-core の `orca` モジュール(`src/core/orca/`)だけが行う(REQ-208)。このモジュールは、次の関数を公開し、それ以外の層は Orca の CLI の引数やJSON の形を知らない。

| 関数 | 使う Orca の CLI |
| --- | --- |
| `createRun(objective)` | `orca orchestration run-create --environment local --objective <text> --json` |
| `currentRun()` | `orca orchestration run-current --json` |
| `createTask(runId, title, displayName, specFile, parentTaskId?)` | `orca orchestration task-create --environment local --run <id> --task-title <title> --display-name <text> --spec-file <path> [--parent <id>] --json` |
| `startWorker(params)` | `orca orchestration worker-start --environment local --run <id> --task <id> --worktree path:<path> --agent <agent> [--model <id> [--effort <level>]] [--retry-of <dispatch>] --json` |
| `showWorker(dispatchId)` | `orca orchestration worker-show --dispatch <id> --json` |
| `listWorkers(runId)` | `orca orchestration worker-list --run <id> --json` |
| `stopWorker(dispatchId)` | `orca orchestration worker-stop --dispatch <id> --json` |
| `abandonWorker(dispatchId)` | `orca orchestration worker-abandon --dispatch <id> --json` |
| `requestShow(requestId)` | `orca orchestration request-show --request <id> --json`(`completed`・`pending`・`absent` を返す。`absent` は「何も起きなかった」ことの証明にならない) |
| `runUse(runId)` | `orca orchestration run-use --id <id> --json` |
| `launchAgent(params)` | `orca agent launch --agent <agent> --worktree path:<path> --prompt <text> [--model <id> [--effort <level>]] --json` |
| `readInbox(runId)` | `orca orchestration inbox --run <id> --full --json` |
| `sendToRun(runId, subject, bodyFile)` | `orca orchestration send --to run:<id> --type status --subject <text> --body-file <path> --json` |
| `createWorktree(params)` | `orca worktree create --repo path:<repo> --name <name> --branch <branch> --base-branch <ref> [--parent-worktree path:<path> \| --no-parent] [--agent <agent> --prompt <text> [--model <id> [--effort <level>]]] --setup <policy> --json` |
| `showWorktree(selector)` | `orca worktree show --worktree <selector> --json` |
| `listRepos()` | `orca repo list --json` |

呼び出しは `child_process.execFile` で行い、シェルを通さない(引用符の問題を避けるため)。複数行の文字列は一時ファイルに書いて `--spec-file`、`--body-file` で渡す。Orca が `runtime_unavailable` を返したときだけ、2 秒間隔で最大 5 回まで再試行する。状態を変える呼び出しで結果が不明になったときは再試行せず、エラーに含まれる request ID を記録して `orca orchestration request-show` コマンドで確かめる([09-failure-recovery.md](09-failure-recovery.md))。
