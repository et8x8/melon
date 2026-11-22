# 07. Orca プラグインの仕様

Pod プラグインは、人間が Pod を操作する画面と、Orca の中で常に動く見張り役を担います。プラグインの作り方の一般的な手順は、Orca 同梱のガイド(`orca skills get orca-plugin-authoring`)に従います。この文書は Pod に固有の仕様だけを書きます。

## マニフェスト `plugin/orca-plugin.json`

```json
{
  "manifestVersion": 2,
  "id": "pod",
  "name": "Pod",
  "version": "0.1.0",
  "description": "複数の AI エージェントが統括・実装・レビューを分担して、1 件の開発依頼を進めます。",
  "engines": { "orca": ">=1.4.268" },
  "execution": "trusted-worker",
  "pluginApi": 1,
  "main": "dist/worker.mjs",
  "contributes": {
    "panels": [
      { "id": "pod", "title": "Pod", "icon": "bot", "entry": "src/panel/index.tsx", "ui": "components" }
    ],
    "commands": [
      { "id": "pod.openPanel", "title": "Pod: パネルを開く" }
    ],
    "statusBarItems": [
      { "id": "pod", "text": "Pod", "icon": "bot", "tooltip": "Pod の判断待ち", "command": "pod.openPanel" }
    ],
    "events": [
      { "on": "agent.status.changed" },
      { "on": "workspace.removed" }
    ],
    "hooks": [
      { "event": "agent.tool.before" }
    ],
    "settings": [
      {
        "key": "podHome",
        "title": "Pod のデータの場所",
        "description": "空なら環境変数 POD_HOME、それもなければ ~/.pod を使う(絶対パス)",
        "type": "string",
        "default": ""
      }
    ]
  },
  "capabilities": [
    { "kind": "agent:read" },
    { "kind": "workspace:read" },
    { "kind": "workspace:write" },
    { "kind": "notifications:show" },
    { "kind": "settings:own" },
    { "kind": "storage:own" }
  ]
}
```

- フック `agent.tool.before` には `onError: "deny"` を付けない。このフックは Pod 以外のエージェントのツール実行にも呼ばれるため、Pod の不具合で利用者のほかの作業を止めないよう、失敗時は通す(fail open)。Pod に関係するかどうかの判定と拒否の判定は、`await` を挟まずにメモリ上の索引だけで行う(Orca のガイドの指示。2 秒を超えると通される)。
- `engines.orca` は、この設計で確認した 1.4.268 にする。実装時に使う API の `Since` を `orca plugin validate` で確かめる。
- `pod.openPanel` コマンドのハンドラーは、`commands.run` ではなく、パネルを開く手段を事前検証 S9 で確かめて実装する。

## ファイル構成

```text
plugin/
├── orca-plugin.json
├── tsconfig.json                 ./.orca/types/tsconfig.json を継承する
├── src/
│   ├── worker/
│   │   ├── index.ts              activate(orca)。各部品の登録
│   │   ├── watcher.ts            ~/.pod/runs の監視と索引の更新
│   │   ├── handlers.ts           パネルからの要求(plugin.request)の処理
│   │   ├── agentStatus.ts        agent.status.changed の処理
│   │   ├── toolGuard.ts          agent.tool.before の判定(純粋関数)
│   │   ├── notify.ts             通知とステータスバー
│   │   └── launcher.ts           ~/.pod/bin/podctl の書き出し
│   ├── panel/
│   │   ├── index.tsx             パネルの入口
│   │   ├── RunList.tsx
│   │   ├── RunDetail.tsx
│   │   ├── NewRequestForm.tsx
│   │   └── confirm.tsx           2 段階の確認
│   └── shared/
│       └── protocol.ts           パネルとワーカーの要求・イベントの型(declare module 'orca')
└── dist/                         esbuild の出力(worker.mjs、podctl.mjs)。コミットする
```

pod-core(`src/core/`)はリポジトリの直下にあり、プラグインのワーカーと `podctl` コマンドの両方に esbuild で同梱します([10-implementation-plan.md](10-implementation-plan.md) の「リポジトリ構成」)。

## ワーカー

### 起動時(`activate`)

1. Pod のデータの場所を決める(設定 `podHome` → 環境変数 `POD_HOME` → `~/.pod`)。
2. `~/.pod/bin/podctl` を書き出す(内容が同じなら書かない)。中身は次のとおりで、実行権限(`0755`)を付ける。

   ```sh
   #!/bin/sh
   # Pod プラグインが自動で書き出すファイル。編集しないこと。
   exec node "<プラグインのフォルダーの絶対パス>/dist/podctl.mjs" "$@"
   ```

3. 監視(下の「監視と索引」)を始める。
4. ステータスバーを更新する。
5. パネル向けの要求ハンドラーを登録する。

### 監視と索引

- `~/.pod/runs` ディレクトリを `fs.watch`(再帰)で監視し、`run.json` が変わったら読み直す。`fs.watch` が使えない場合に備え、2 秒ごとに各 `run.json` の更新時刻も確かめる。
- 読み直すたびに、次の索引をメモリに作る。
  - ワークツリーのパス → `{ runId, role: "lead" | "implementer" | "reviewer", attemptId, scope, allowMergeOf }`(完了・中止していない実行だけ。`allowMergeOf` は、指示書で統合ブランチのマージを求めた試行のときだけ、そのコミット)
  - Orca のワークスペース ID → ワークツリーのパス(`workspace.list` で取る。ワークスペースの作成・削除のイベントでも更新する)
- 索引が変わったら、パネルに `pod.changed` イベントを送り、通知とステータスバーを更新する。

### 通知とステータスバー

- 開いている判断待ちが新しく増えたら、1 件ごとに `notifications.show` で通知する。題名は `Pod: <実行ID>`、本文は判断待ちの要約。同じ判断待ちを 2 回通知しない(通知済みの ID を `storage` に保存する)。
- ステータスバーは、開いている判断待ちの合計が 0 なら `Pod`、1 以上なら `Pod: 判断待ち <件数>`(`icon` は `bell`)にする。

### エージェントの状態(`agent.status.changed`)

1. 受け取った `workspaceId` から索引でワークツリーを引き、Pod の担当(統括を含む)でなければ無視する。
2. `state` が `waiting` または `blocked` になったら、pod-core の `openAgentWaiting` を呼び、判断待ち(`agent_waiting`、要約「<役割> <試行ID> が人間の操作(権限の確認など)を待っています」)を開く。
3. `state` が `working` または `done` になったら、同じ端末の `agent_waiting` を `resolveAgentWaiting` で閉じる。

プラグインは、この情報を試行の状態の判定には使いません(生存の判定は Orca の `worker-show` に任せる)。

### パネルからの要求

| 要求名 | 入力 | 出力 | 処理 |
| --- | --- | --- | --- |
| `pod.listRuns` | なし | 実行の要約の配列(ID、目的の先頭、状態、開いている判断待ちの数、更新日時) | `listRuns()` |
| `pod.getRun` | `{ runId }` | `run.json` と `request.json` の内容 | `loadRun()` |
| `pod.getPlan` | `{ runId, version }` | 計画の版の内容と、承認済みの版との差分(追加・変更・削除されたタスクのキー) | ファイルを読む |
| `pod.listRepos` | なし | リポジトリの一覧(ID、名前、パス) | `orca repo list --json` |
| `pod.createRun` | 開発依頼の入力 | `{ runId }` またはエラー | `createRun()` |
| `pod.decidePlan` | `{ runId, version, hash, decision, reason? }` | 成功またはエラー | `decidePlan()` |
| `pod.decideHandoff` | `{ runId, candidateId, commit, decision, reason? }` | 成功またはエラー | `decideHandoff()` |
| `pod.cancelRun` | `{ runId, reason? }` | 成功またはエラー | `cancelRun()` |
| `pod.forceCancelRun` | `{ runId }` | 成功またはエラー | `forceCancelRun()` |
| `pod.relaunchLead` | `{ runId }` | 成功またはエラー | `relaunchLead()` |
| `pod.notifyLead` | `{ runId }` | 成功またはエラー | 統括への知らせ(Run へのメール)を送り直す。`notifyLead()` |
| `pod.readFile` | `{ runId, path }` | ファイルの末尾 200 行 | 実行のディレクトリの中の、`attempts/`、`candidates/`、`briefs/` の下のファイルだけを読む。それ以外のパスは拒否する |
| `pod.openWorkspace` | `{ worktreePath }` | 成功またはエラー | 索引でワークスペース ID を引き、`workspace.open` |
| `pod.focusTerminal` | `{ terminalId }` | 成功またはエラー | `terminal.focus` |

`createRun`、`decide...`、`cancel...` は時間がかかる(Orca の CLI を呼ぶ)ため、パネルからは `timeoutMs: 120000` で呼びます。

### ツールの実行前フック(`agent.tool.before`)

`toolGuard.ts` の判定関数は、`(event, index) => { deny: string } | undefined` の純粋関数として作り、単体テストで網羅します。

1. `event.workspaceId` から索引で Pod の担当を引く。担当でなければ `undefined`(通す)。
2. `event.agent` が Claude Code でなければ `undefined`(Orca は Claude Code 以外の結果を無視するため)。
3. 次の表で拒否するものに当たれば `{ deny: "<理由>。Pod の担当(<役割>)にはこの操作が許されていません。" }` を返す。

| 対象 | 統括 | 実装担当 | レビュー担当 |
| --- | --- | --- | --- |
| ファイルを書くツール(`Edit`、`Write`、`MultiEdit`、`NotebookEdit`) | 一時ディレクトリの下以外を拒否 | 一時ディレクトリの下と、ワークツリーの中でタスクの変更範囲に一致するパス以外を拒否 | 一時ディレクトリの下以外を拒否 |
| `Bash` の `git push` | 拒否 | 拒否 | 拒否 |
| `Bash` の `git` の変更系サブコマンド(`commit`、`merge`、`rebase`、`reset`、`checkout`、`switch`、`restore`、`stash`、`cherry-pick`、`revert`、`am`、`apply`、`clean`、`branch`(`-d`、`-D`、`-m`、`-f` 付き)、`tag`、`worktree`、`update-ref`) | 拒否 | `commit` 以外を拒否(`add` は許す)。ただし、指示書で統合ブランチのマージを求めた試行([08-git-workflow.md](08-git-workflow.md) の「統合」)では、索引に記録したコミットを引数にした `git merge <コミット>` と、競合解消後の `git merge --continue` を許す | 拒否 |
| `Bash` の `gh pr`、`gh api`、`gh repo` | 拒否 | 拒否 | 拒否 |
| `Bash` の `orca orchestration` の `worker-start`、`worker-stop`、`worker-abandon`、`worker-release`、`task-create`、`task-update`、`dispatch`、`gate-resolve`、`reset` と、`orca terminal send`、`orca worktree rm` | 拒否 | 拒否 | 拒否 |
| Pod のデータの場所(`~/.pod`)を含む `Bash` のコマンド | `~/.pod/bin/podctl` の実行以外を拒否 | 拒否 | 拒否 |
| Pod のデータの場所の下のパスへの読み書き(`Read` を含む) | 拒否 | 拒否 | 拒否 |

- 「一時ディレクトリ」は、プラグインのワーカーの `os.tmpdir()` の実パス(`fs.realpathSync` で解決したもの)。計画、修正タスク、報告、返信のファイルを書く場所として各役割の指示書で指定している。パスの比較は、ツールの入力のパスも実パスに解決してから行う。
- `Bash` の判定は、コマンド文字列を `;`、`&&`、`||`、`|`、改行で区切った各部分について、先頭の環境変数の代入と `sudo`、`env`、`command` を除いた単語で行う。`sh -c`、`bash -c`、`eval` を含むコマンドは、中身を判定できないため、Pod の担当には拒否する。
- この判定は抜け道をすべて塞ぐものではない(シェルの書き方を工夫すれば回避できる)。目的は誤操作の防止で、最終的な防御は `podctl` コマンドの事後検査([08-git-workflow.md](08-git-workflow.md))。
- 拒否したら、拒否を返した後で(`void` で待たずに)イベント `guard.denied` を記録する。記録は試行のディレクトリの `guard.jsonl` に追記する(`run.json` は更新しない)。

Codex などフックの結果が反映されないエージェントについては、拒否はできませんが、同じ判定で違反に当たる操作を `guard.jsonl` に「検出」として記録し、Pod パネルの試行の詳細に表示します。

## パネル

components パネル(`"ui": "components"`)で作ります。使う部品は Orca の components の一覧にあるもの(`Stack`、`Row`、`Heading`、`Text`、`Badge`、`Button`、`List`、`ListItem`、`Table`、`KeyValue`、`Markdown`、`CodeView`、`Callout`、`Collapsible`、`Tabs`、`Field`、`Input`、`Textarea`、`Select`、`EmptyState`、`RelativeTime`)に限ります。

### 画面の構成

```text
┌ Pod ─────────────────────────────────────┐
│ [新しい開発依頼]                [再読み込み] │
│ ─ 実行 ─────────────────────────────────  │
│ ● r-261122-k3x9 ログイン画面の改修          │
│   計画の承認待ち · 判断待ち 1 · 3分前       │
│ ○ r-261121-a7b2 CSV 出力の追加              │
│   完了 · 1日前                              │
│ ─ r-261122-k3x9 ───────────────────────── │
│ [判断待ち] 計画 v2 の承認待ち [計画を見る]   │
│ ▸ 開発依頼                                  │
│ ▾ 計画 v2(承認待ち、ハッシュ 3fa9c1e2)     │
│   要約 …                                    │
│   | キー | タイトル | 変更範囲 | 依存 |      │
│   [承認] [差し戻し]                          │
│ ▸ タスク(3 件: 統合済み 1、作業中 1、…)    │
│ ▸ 成果候補                                  │
│ ▸ 統括   [統括を表示] [統括を再起動]         │
│ [実行を中止]                                │
└───────────────────────────────────────────┘
```

| 区画 | 表示するもの | 操作 |
| --- | --- | --- |
| 実行の一覧 | `List`。実行 ID、目的の先頭 40 文字、状態の表示名、開いている判断待ちの数、更新日時(`RelativeTime`) | 選ぶと詳細を表示する |
| 判断待ち | 選んだ実行の開いている判断待ちを `Callout`(警告の色)で並べる | 種類に応じて該当の区画を開くボタン |
| 開発依頼 | `KeyValue`。リポジトリ、基準ブランチと基準コミット、目的、変更範囲、完了条件、検証コマンド | なし |
| 計画 | 承認待ちの版があればそれを、なければ承認済みの版を表示する。版の番号、状態、ハッシュの先頭 8 文字、要約(`Markdown`)、タスクの表(キー、タイトル、変更範囲、依存先)。改訂版なら、承認済みの版からの追加・変更・削除を `Badge` で示す。各タスクは `Collapsible` で説明と完了条件を表示する | 承認待ちのときだけ「承認」「差し戻し」 |
| タスク | `Table`。キー、種類、タイトル、状態、試行の数、現在の試行の担当(エージェント)と状態 | 行を選ぶと試行の詳細(検査の問題点、報告、`guard.jsonl` の記録、ワークツリーのパス)を表示する。「ワークツリーを開く」 |
| 成果候補 | 最新の成果候補の ID、コミット、状態。検証の結果の表(コマンド、終了コード、時間)。差分の統計(`CodeView`)。所見の表(ID、必須か、ファイル、要約) | 検証の行を選ぶとログの末尾を `CodeView` で表示する。成果の承認待ちのときだけ「承認」「差し戻し」 |
| 統括 | 統括のワークツリー、エージェントの状態(`agents.list`) | 「統括を表示」(`terminal.focus`)、「統括を再起動」 |
| 中止 | なし | 「実行を中止」(完了・中止以外)、「中止を確定」(中止処理中で停止を確認できない担当があるとき) |

### 人間の判断の操作

承認・差し戻し・中止・統括の再起動は、誤操作を防ぐため 2 段階にします(`confirm.tsx`)。

1. ボタンを押すと、確認の `Callout` を表示する。内容は対象を特定する情報(計画なら版の番号とハッシュの先頭 8 文字、成果候補なら ID とコミットの先頭 8 文字)と、操作の結果(例:「承認すると、実装担当の割り当てが始まります」)。差し戻しと中止には理由の `Textarea` を付ける(差し戻しは必須)。
2. 「確定」を押すと、ワーカーに要求を送る。表示していた対象(版とハッシュ、成果候補とコミット)をそのまま要求に入れる。ワーカーが `stale_decision` を返したら、「表示している内容が古くなりました」と出して読み直す。

### 新しい開発依頼の入力

| 項目 | 部品 | 検査 |
| --- | --- | --- |
| リポジトリ | `Select`(`pod.listRepos` の結果) | 必須 |
| 基準ブランチ | `Input`(既定 `main`) | 必須 |
| 目的 | `Textarea` | 1〜4000 文字 |
| 変更範囲 | `Textarea`(1 行に 1 つの glob) | 1〜50 行、各行が glob の文法に合う |
| 完了条件 | `Textarea` | 1〜4000 文字 |
| 検証コマンド | `Textarea`(1 行に 1 つのコマンド) | 0〜10 行 |

「作成」を押すと `pod.createRun` を送ります。入力の誤りは、ワーカーの返すエラーを各項目の `Field` の `error` に表示します。作成に成功したら、その実行を選んだ状態にします。

### 状態の表示名

| 値 | 表示名 | `Badge` の色(`tone`) |
| --- | --- | --- |
| `planning` | 計画中 | 既定 |
| `awaiting_plan_approval` | 計画の承認待ち | 警告 |
| `executing` | 実行中 | 情報 |
| `reviewing` | レビュー中 | 情報 |
| `awaiting_handoff_approval` | 成果の承認待ち | 警告 |
| `completed` | 完了 | 成功 |
| `cancelling` | 中止処理中 | 警告 |
| `cancelled` | 中止 | 既定 |

`tone` の実際の値は、Orca の components の `Tone` 型の値から選びます(`orca plugin types` が書き出す型定義で確かめる)。タスク、試行、成果候補の状態の表示名は [04-state-machines.md](04-state-machines.md) の状態遷移図の日本語名を使います。

## テスト

- `toolGuard.ts` の判定関数: 上の表の各セルについて、拒否する例と通す例を 1 つ以上。
- ワーカー: Orca の `mountWorker` を使い、`agent.status.changed` で判断待ちが開閉すること、`pod.decidePlan` が `stale_decision` を返す場合。
- パネル: `orca plugin check` で、実行がないとき、計画の承認待ち、成果の承認待ち、中止処理中の 4 つの表示を確かめる(`src/panel.check.ts`)。
