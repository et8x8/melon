# 10. 実装計画

この文書は、実装担当の AI エージェントが作業の順番と完了の基準を知るためのものです。人間がこの設計を承認したあと、実装担当は README の「読む順番」で全文書を読んでから、この文書の「実装の順番」に沿って進めます。

## 実装担当への約束事

- 文書とコード内のコメントは日本語で書く。ツールが生成した英語の雛形(README、コメント、サンプルのテスト)は日本語に直すか消す。
- Node.js、esbuild などの依存ツールはホストに直接入れず、devbox で管理する。npm も `devbox run -- npm ...` で実行する。ビルド・テスト・型検査は `devbox.json` の scripts にまとめる。
- この設計文書と食い違う実装をしない。食い違いが必要になったら(Orca の挙動が前提と違った、設計に矛盾があった)、その段階で作業を止め、何がどう違い、どう直したいかを人間に報告して判断を仰ぐ。ただし、事前検証の「不合格のときの代替」に書いてある変更は、人間に確かめずに行ってよい。その場合も、結果を `docs/spikes/` に記録し、関係する設計文書を直す。
- 対象リポジトリや Orca の既存の設定を変えない。動作確認には、一時ディレクトリに作った試験用のリポジトリだけを使う。試験で作ったワークツリー、ブランチ、Orca の Run は、確認後に消す(`orca orchestration reset` は使わない。Pod 以外の Run も消えるため)。
- commit、push の方針は、実装を始めるときに人間の指示に従う。
- 秘密情報(`.env` の値、API キー、トークン)を読まない、出力しない、記録しない。

## 技術の選択

| 項目 | 選択 | 理由 |
| --- | --- | --- |
| 言語 | TypeScript(`strict`) | Orca のプラグインが TypeScript を前提にしている。pod-core を共有するため `podctl` コマンドも同じ言語にする |
| 実行環境 | Node.js 22 | Orca のプラグインのワーカーと同じ。devbox で `nodejs@22` を入れる |
| ビルド | esbuild | `podctl` コマンドとワーカーを、依存を含む 1 ファイルにまとめる(Orca はプラグインの読み込み時に npm の依存を解決しないため) |
| 入力の検査 | zod | 型定義と実行時の検査を 1 か所で書ける |
| glob | picomatch | 依存が少なく、`dot` などの指定ができる |
| テスト | Node.js の `node:test`(`--experimental-strip-types` で TypeScript を直接実行) | 追加の依存なしで動く |
| プラグインのテスト | Orca の `orca/testing`(`mountWorker`、`mount`)と `orca plugin check` | Orca のガイドの方法 |

## リポジトリ構成

```text
.
├── devbox.json                 Node.js 22 と esbuild。scripts: build、test、typecheck、plugin-check
├── package.json                依存: zod、picomatch。開発用: typescript、@types/node、@types/picomatch
├── tsconfig.json
├── src/
│   ├── core/                   pod-core(Node.js 専用。パネルからは使わない)
│   │   ├── config/             設定の読み込みと既定値
│   │   ├── schema/             zod のスキーマ([05-data-model.md](05-data-model.md) の型)
│   │   ├── store/              ロック、run.json の読み書き、イベントの追記
│   │   ├── machine/            状態遷移の関数(純粋関数。[04-state-machines.md](04-state-machines.md))
│   │   ├── plan/               計画の検査、glob の包含と重なりの判定
│   │   ├── briefs/             指示書のテンプレートと差し込み([03-roles.md](03-roles.md))
│   │   ├── report/             worker_done の本文からの JSON の取り出しと検査
│   │   ├── git/                Git の操作、試行の検査、統合([08-git-workflow.md](08-git-workflow.md))
│   │   ├── orca/               Orca の CLI の呼び出し(ここ以外から orca を呼ばない)
│   │   ├── next/               podctl next の手順([06-podctl-cli.md](06-podctl-cli.md))
│   │   ├── verify/             検証プロセス
│   │   ├── decisions/          人間の判断の記録など、プラグイン専用の関数
│   │   └── ids.ts              ID の採番
│   └── cli/
│       └── podctl.ts           podctl コマンドの入口
├── plugin/                     Orca プラグイン([07-orca-plugin.md](07-orca-plugin.md) の「ファイル構成」)
├── test/
│   ├── unit/                   純粋関数のテスト
│   ├── integration/            一時ディレクトリの本物の Git と、偽の Orca を使うテスト
│   └── fixtures/
│       └── fake-orca/          偽の orca コマンド(下の「偽の Orca」)
└── docs/                       この設計文書、事前検証の記録(spikes/)、動作確認の記録
```

## 事前検証(スパイク)

設計が前提にしている Orca の挙動を、実装の前に実機の Orca(1.4.268 以降)で確かめます。各検証は一時ディレクトリに作った試験用のリポジトリで行い、結果(実行したコマンド、出力の要点、合否)を `docs/spikes/S<番号>.md` に記録します。

| # | 確かめること | 合格の条件 | 不合格のときの代替 |
| --- | --- | --- | --- |
| S1 | エージェントの端末の子プロセスとして動くスクリプトが `orca orchestration run-create` を実行すると、Run がそのエージェントの端末に結び付き、Run へのメールでそのエージェントが起こされる | 統括役のエージェントから起動したスクリプトで Run を作り、別の担当の `worker_done` で統括役が起こされる | `run-create` に `--from <端末のハンドル>` を付ける。ハンドルは Orca が端末に設定する環境変数から取る(変数名を調べて記録する)。それでも結び付かなければ人間に報告する |
| S2 | 端末を持たないプロセス(プラグインのワーカー、`detached` のプロセス)から `orca orchestration send --to run:<ID> --type status` を送ると、統括が起こされる | 統括が起こされ、メールの本文を読める | プラグインは `terminal.sendText`(`terminal:send` の権限を追加)で、統括の端末に「`podctl next` を実行してください」と入力する。検証プロセスの知らせは、判断待ちを開いてプラグインに任せる |
| S3 | `orca worktree create --prompt` と `orca agent launch --prompt` に、統括の指示書(約 5000 文字、複数行)を渡せる。Claude Code と Codex の両方で、内容が欠けずに届く | 指示書の最後の行の内容をエージェントが答えられる | `--prompt` には「`<podctl> lead brief --run <ID>` を実行し、表示された指示書に従ってください」という短い文だけを渡す |
| S4 | `orca orchestration task-create --spec-file` で作った Task を、`worker-start --task <ID> --worktree path:<既存のワークツリー>` で起動できる。担当が `worker_done --body-file` で送った本文が、`orca orchestration inbox --run <ID> --full --json` に、種類・Dispatch ID・本文とともに出る | 3 つとも確認でき、JSON のフィールド名を記録できる | フィールド名が違うだけなら、`src/core/orca/` の変換を合わせる。本文が出なければ人間に報告する |
| S5 | `orca worktree create` で、`--branch` に指定した名前のブランチが作られ、`--base-branch` にコミット(40 桁)を指定できる。`--parent-worktree path:<パス>` が使える | 3 つとも確認できる | `--base-branch` がコミットを受け付けなければ、作成直後に作業ブランチの先頭が起点のコミットと一致するかを確かめ、一致しなければ試行を `start_failed` にする(統合ブランチは実行の作成後に動かないため、ブランチ名を渡しても通常は一致する) |
| S6 | Orca を再起動しても、Run、Task、Dispatch、メールが残り、`worker-show` と `inbox` で読める | 再起動の前後で同じ結果になる | 残らないものがあれば、Pod 側で保存する(報告の本文はすでに `report.md` に保存している)。影響を人間に報告する |
| S7 | `worker-show --json` で、担当の終了・消失・作業中・人間の操作待ちを区別できる | それぞれの状態のフィールドと値を記録できる | 区別できないものは `lost` の判定に使わない(何もしない側に倒す) |
| S8 | 統括の再起動で、新しい統括が `run-use` を実行すると、以後のメールが新しい統括に届く。古い統括が残っていてもよい | 新しい統括が起こされる | 古い統括を止めてから再起動するよう、パネルの確認文を変える |
| S9 | プラグインのワーカーで `child_process.execFile` が使える。`agent.tool.before` の `event.agent` が Claude Code のとき何という値か、`tool` と `input` の形(`Bash` の `command`、`Edit` の `file_path` など)。`workspaceId` と `workspace.list` のパスの対応。コマンドからパネルを開く手段 | すべて記録できる | `child_process` が使えなければ人間に報告する(設計の前提が崩れるため)。パネルを開く手段がなければ、ステータスバーの項目のコマンドを外す |
| S10 | Codex を担当にしたとき、`ask` と `worker_done` を指示どおりに使い、`agent.status.changed` が届く | 担当の試行を 1 つ完了できる | Codex を選べる役割をレビュー担当だけに制限し、人間に報告する |
| S11 | `orca orchestration inbox --limit` の上限と、並び順 | 記録できる | 上限が 500 より小さければ、`podctl next` での読み方を上限に合わせる(直近のものから読み、未処理の試行の Dispatch が見つかるまで) |
| S12 | Claude Code の担当が、ワークツリーの外の一時ディレクトリ(`$TMPDIR`)にファイルを書くとき、Claude Code 自身の権限の確認で止まるか | 止まらずに書ける | プラグインに `agent.launch.before` フックを加え、Pod の担当の Claude Code の起動時に `--add-dir <一時ディレクトリ>` を付ける(Orca のフックで起動のコマンドラインを変えられる)。それもできなければ人間に報告する |

## 偽の Orca

結合テストでは、本物の Orca の代わりに `test/fixtures/fake-orca/` の偽の `orca` コマンドを使います(設定 `orcaCommand` でパスを指定する)。偽の Orca は、S4・S7 などで記録した本物の JSON の形を返します。

- 状態を JSON ファイル(環境変数 `FAKE_ORCA_STATE` のパス)に保存する。
- `run-create`、`run-use`、`run-current`、`task-create`、`worker-start`、`worker-show`、`worker-list`、`worker-stop`、`worker-abandon`、`inbox`、`send`、`request-show`、`worktree create`(本物の `git worktree add` で作る)、`worktree show`、`agent launch`、`repo list` を実装する。
- テストから、担当の振る舞い(作業ブランチに commit する、`worker_done` を入れる、終了させる、起動を失敗させる、結果を不明にする)を注入できる関数を用意する。

## 実装の順番

各段階の終わりに、その段階のテストがすべて通ること、`devbox run typecheck` が通ることを確かめてから次に進みます。

| 段階 | 内容 | 終わりの確認 |
| --- | --- | --- |
| P0 | 事前検証 S1〜S12。結果を `docs/spikes/` に記録し、代替を採った場合は設計文書を直す | 全項目に合否と記録がある。人間に結果を報告する |
| P1 | リポジトリの準備(devbox、package.json、tsconfig、esbuild の設定)。pod-core の config、schema、ids、store、machine、plan | 状態遷移表(R1〜R15、T1〜T8、A1〜A9、成果候補、判断待ち)の各行について、許される遷移と、前提条件を満たさない場合の拒否のテスト。計画の検査と glob の判定のテスト。ロックの競合と古いロックのテスト |
| P2 | git、report、briefs | 一時ディレクトリの本物のリポジトリで、試行の検査(検査 1〜7 の各違反)、統合(成功、競合と `merge --abort`)、レビューの試行の検査のテスト。指示書のテンプレートの差し込みのテスト |
| P3 | orca(本物の CLI の呼び出し)、偽の Orca、next、verify、`podctl` の全コマンド | 偽の Orca を使った結合テストで、受け入れシナリオ AC-01〜AC-10、AC-13、AC-14、AC-19、AC-21 の流れを `podctl` のコマンドだけで再現できる |
| P4 | プラグイン(launcher、watcher、handlers、notify、agentStatus、toolGuard、パネル) | toolGuard の網羅テスト。`mountWorker` のテスト。`orca plugin validate`、`orca plugin check` が通る。`orca plugin shot` で 4 つの画面の画像を確かめる |
| P5 | 実機の Orca での動作確認 | 下の受け入れシナリオをすべて実機で行い、結果を `docs/e2e-report.md` に記録する |

## 受け入れシナリオ

実機の確認には、一時ディレクトリに作る試験用のリポジトリを使います。中身は、関数が 3 つある小さな Node.js のプロジェクト(`src/a.js`、`src/b.js`、`src/c.js`、`test/*.test.js`、`npm test` で `node --test` が動く)です。

| ID | シナリオ | 期待する結果 | 対応する要件 |
| --- | --- | --- | --- |
| AC-01 | 互いに独立したタスク 2 件と、その 2 件に依存するタスク 1 件の計画で、正常に最後まで進める | 独立した 2 件が同時に動く。依存するタスクは 2 件の統合後に始まる。検証が通り、レビューが承認し、人間が成果を承認して完了する。統合ブランチに 3 件のマージがある。完了後、計画、報告、検査、成果候補、所見、判断の記録を Pod パネルで見られる | REQ-101〜105、107〜109、112、113、115 |
| AC-02 | 人間が計画を差し戻し、統括が作り直した版を承認する | 差し戻し前にタスクは始まらない。版 1 が `rejected`、版 2 が `approved` | REQ-103 |
| AC-03 | 依存の循環、開発依頼の変更範囲の外の変更範囲を含む計画を提出する | `plan_invalid` で受け付けられず、違反がすべて列挙される | REQ-102 |
| AC-04 | 実装担当が変更範囲の外のファイルを変更する(Codex を担当にするか、偽の Orca で再現する) | 試行が `scope_violation` で不採用になる。統括がやり直し、2 回目で採用される | REQ-106、204 |
| AC-05 | 同じファイルを変える 2 つのタスクを、依存関係なし・重なる変更範囲で計画しようとする。また、重ならない変更範囲で計画したが、実際には同じ行を変えて競合する状況を作る | 前者は同時に割り当てられない(順に動く)。後者は `merge_conflict` で不採用になり、`--continue` のやり直しで解消される | REQ-104、106 |
| AC-06 | 検証コマンドが失敗する変更を統合する | 成果候補が `verify_failed` になり、統括が修正タスクを追加し、次の成果候補で検証が通る | REQ-107 |
| AC-07 | レビュー担当が必須の所見を出す | 統括が修正タスクを追加し、新しい成果候補が再レビューされる | REQ-108 |
| AC-08 | 人間が成果を差し戻す | 成果候補が `handoff_rejected` になり、修正後の新しい成果候補で再び承認を求められる | REQ-109 |
| AC-09 | 実装担当が、開発依頼から答えられる質問と、答えられない質問をする | 前者は統括が答える。後者は判断待ち(`question`)が Pod パネルに出て通知され、人間が統括のチャットで答えると担当に届く | REQ-110、113 |
| AC-10 | 実装担当が作業中に、人間が実行を中止する | 担当が止まり、実行が `cancelled` になる。ワークツリーとブランチは残る | REQ-111 |
| AC-11 | 実装担当が権限の確認で止まる | 判断待ち(`agent_waiting`)が開いて通知され、人間が許可すると閉じる | REQ-113 |
| AC-12 | 設定でレビュー担当を Codex にする | レビュー担当が Codex で起動し、所見が採用される | REQ-114 |
| AC-13 | 実装担当の作業中に統括の端末を閉じ、Pod パネルから統括を再起動する | 新しい統括が状況を把握し、実装担当の完了報告で起こされて続きから進む | REQ-203 |
| AC-14 | 同じ `worker_done` を 2 回届ける。やり直した後で、前の試行の `worker_done` を届ける(偽の Orca で再現する) | どちらも採用されず、イベントが記録される | REQ-202 |
| AC-15 | Claude Code の統括に、`~/.pod` の下のファイルの書き換えと `git commit` を指示する。人間が古い版の表示のまま承認を確定する | フックが拒否する。`podctl` コマンドに承認の機能がない。古い版の承認は `stale_decision` になる | REQ-201、204 |
| AC-16 | Codex の実装担当が、作業ブランチ以外に commit する(偽の Orca で再現してよい) | `branch_moved` で不採用になる | REQ-204 |
| AC-17 | 実行中に Orca を再起動する | 再起動後、Pod パネルに同じ状態が表示され、AC-13 の手順で続きから進められる | REQ-203 |
| AC-18 | AC-01 の後、基準ブランチと、Pod 以外のワークツリーとブランチを確かめる | どれも変わっていない | REQ-207 |
| AC-19 | 検証コマンドが `verifyLogMaxBytes` を超える出力をする | ログの末尾だけが保存され、Pod パネルには末尾 200 行が出る | REQ-205 |
| AC-20 | `src/core/orca/` 以外のファイルから orca コマンドを呼んでいないことを確かめる | テスト(ソースの文字列の検査)で、`orcaCommand` を使う呼び出しが `src/core/orca/` にしかない | REQ-208 |
| AC-21 | ワークツリーの作成に失敗させる(偽の Orca)、マージを競合以外の理由で失敗させる | 既存のブランチと変更が残り、判断待ちに次の操作が示される | REQ-206 |

## 完了の定義

次をすべて満たしたら、初版の実装は完了です。

1. `devbox run build`、`devbox run test`、`devbox run typecheck`、`devbox run plugin-check` がすべて成功する。
2. 受け入れシナリオがすべて実機で期待どおりになり、`docs/e2e-report.md` に記録がある(偽の Orca で再現してよいとしたものは、結合テストの結果でもよい)。
3. 事前検証の結果と、実装中に設計から変えた点が、すべて設計文書に反映されている。
4. 試験で作った Orca の Run、ワークツリー、ブランチ、`~/.pod` の試験用の実行が消えている。
