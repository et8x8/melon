# Pod 設計文書

**状態: 人間のレビュー前の草案。実装は未承認。**

Pod(仮称)は、Orca(https://orca.dev)上で複数の AI エージェントが「統括」「実装」「レビュー」の役割を分担して、1 件の開発依頼を進める機能です。Pod という名前は、シャチ(orca)の群れを指す英語 pod から取りました。

この文書群は、人間がレビューして承認したあと、そのまま実装担当の AI エージェントに渡して実装できるように書いています。実装担当は、この README の「読む順番」に従って全文書を読んでから作業を始めます。

## 参考にしたもの

- [suisya-systems/claude-org-ja](https://github.com/suisya-systems/claude-org-ja)(コミット `5b6a75f2`、2026-11-22 時点)。Claude Code で「窓口・起動係・作業者・知見整理係」の組織を作るプロジェクト。役割の分離、委譲の指示書と報告の型、人間が判断する境界、状態の正本を 1 か所に置く考え方、中断と再開を参考にした。
- Orca 1.4.268 の `orca orchestration` CLI、プラグイン API(`orca skills get orchestration`、`orca skills get orca-plugin-authoring` で得られる同梱ガイド)と公式ドキュメント(https://orca.dev/docs/cli/orchestration ほか)。

claude-org-ja との主な違いは次のとおりです。

| 観点 | claude-org-ja | Pod |
| --- | --- | --- |
| エージェントの起動と監視 | 専任の Dispatcher エージェントが tmux などのペインを操作する | Orca の supervised worker(`orca orchestration worker-start`)に任せる。起動係の役割は置かない |
| エージェント間の通信 | broker の MCP、または renga-peers MCP | Orca の Run のメール(`worker_done`、`ask`、`reply`、`send`) |
| 状態の正本 | SQLite(`.state/state.db`) | `podctl` コマンドが管理する JSON ファイル群(`~/.pod/`)。状態遷移の検査は `podctl` コマンドが行う |
| 人間の承認 | 窓口のチャットで伝える | Orca のサイドバーに出す Pod パネルのボタンで行う。エージェントは承認を記録できない |
| 対応エージェント | Claude Code | 役割ごとに Claude Code または Codex を選べる |

## 文書一覧と読む順番

| 順 | 文書 | 内容 |
| --- | --- | --- |
| 1 | [01-requirements.md](01-requirements.md) | 目的、用語、初版の範囲、要件(ID 付き) |
| 2 | [02-architecture.md](02-architecture.md) | 構成要素、Orca と Pod の責務分担、全体の流れ(シーケンス図) |
| 3 | [03-roles.md](03-roles.md) | 統括・実装担当・レビュー担当の責務と禁止事項、指示書(ブリーフ)のテンプレート、報告の形式 |
| 4 | [04-state-machines.md](04-state-machines.md) | 実行、タスク、試行、成果候補の状態遷移図と遷移表 |
| 5 | [05-data-model.md](05-data-model.md) | 保存場所、ファイル構成、JSON の形式、ID の規則、排他制御 |
| 6 | [06-podctl-cli.md](06-podctl-cli.md) | `podctl` コマンドの仕様(引数、前提条件、処理、出力、エラー) |
| 7 | [07-orca-plugin.md](07-orca-plugin.md) | Orca プラグインの仕様(マニフェスト、パネル、ハンドラー、フック、通知) |
| 8 | [08-git-workflow.md](08-git-workflow.md) | ブランチとワークツリーの規則、統合、検証、引き渡し |
| 9 | [09-failure-recovery.md](09-failure-recovery.md) | 障害、重複・遅延したメッセージ、再起動からの復旧 |
| 10 | [10-implementation-plan.md](10-implementation-plan.md) | 実装の順番、事前検証(スパイク)、リポジトリ構成、テスト方針、受け入れシナリオ |

要件の ID(`REQ-xxx`)は 01 で定義し、他の文書から参照します。受け入れシナリオと要件の対応は 10 にあります。

## 文書の約束事

- 「しなければならない」「してはならない」は必須、「してよい」は任意、「推奨」は理由があれば外してよいことを表します。
- Orca の CLI 構文は Orca 1.4.268 の `--help` で確認したものです。確認できていない Orca の挙動は「前提」として書き、[10-implementation-plan.md](10-implementation-plan.md) の「事前検証」で実装前に確かめます。前提が崩れた場合の扱いもそこに書いています。
- 文中の `~/.pod` は、Pod がデータを置くディレクトリです(環境変数 `POD_HOME` で変更できます)。

## レビューで判断してほしい点

設計者(この文書を書いた AI)が仮に決めた点です。レビューで承認または変更してください。

| # | 論点 | 仮の決定 | 理由 |
| --- | --- | --- | --- |
| 1 | エージェントに許す Git 操作の範囲 | 実装担当は自分の作業ブランチにだけ commit してよい。統合ブランチへのマージは `podctl` コマンドが行う。push、プルリクエスト作成、基準ブランチ(開発依頼で指定したブランチ)への反映は誰もしない。統合ブランチを人間に引き渡して終わる | 初版は承認の流れの検証に集中し、外部に影響する操作を持たないため。作業ブランチへの commit がないと、レビュー対象と承認対象を版で特定できない |
| 2 | 対象リポジトリ | 1 件の実行は 1 リポジトリだけを扱う | claude-org-ja は複数プロジェクトを扱うが、初版では統合と承認の単位を単純にするため |
| 3 | 承認の手段 | 人間の承認・差し戻し・中止は Pod パネルのボタンでだけ行う。統括のチャットで「承認します」と書いても承認にならない | AI がチャットの文脈から承認を誤認・捏造するのを防ぐため。チャットだけで完結しないぶん手間は増える |
| 4 | 知見の蓄積 | 報告に含まれる「知見」を記録するだけで、整理する役割(claude-org-ja の Curator)は初版に含めない | 範囲を絞るため |
| 5 | 名前 | 機能名 Pod、コマンド名 `podctl`、プラグイン ID `pod`、データ置き場 `~/.pod` | `pod` は CocoaPods のコマンド名と衝突するため、コマンドは `podctl` にした |
| 6 | Orca の orchestration 機能への依存 | Experimental 機能だが前提とする | 起動・監視・メールを自作すると規模が大きく増えるため。仕様変更の影響を `podctl` コマンドの Orca 接続部分に閉じ込める([02-architecture.md](02-architecture.md)) |
| 7 | Codex を使う役割の安全策 | Codex は Orca のツール実行前フックで操作を拒否できないため、禁止操作を指示書と事後検査(`podctl` コマンドによる Git の状態確認)だけで防ぐ | Orca の仕様上の制約([07-orca-plugin.md](07-orca-plugin.md)) |
| 8 | Orca の Task の使い方 | Orca の Task の依存関係(`--deps`)は使わず、依存と割り当ては Pod が管理する。試行ごとに Orca の Task を作る | やり直しの試行に、前回の失敗理由を含む別の指示書を渡すため(Orca の Task の指示は作成後に変えられない)。Orca の「同じ Task で 3 回起動に失敗すると止まる」仕組みは起動の失敗にだけ働き、作業のやり直しの上限は Pod の設定(既定 3 回)で決める([02-architecture.md](02-architecture.md)) |
