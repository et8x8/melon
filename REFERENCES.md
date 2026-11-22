# 参照資料と設計判断

対象読者は設計の根拠を確認するレビュアーと実装担当者。公開資料で確認できた事実と、そこから選んだ初版の案を以下に記す。

## claude-org-ja

確認対象はコミット `5b6a75f2a73cc9157a5bcb37b80ebbc4b3313bde`。公開文書とリポジトリ構成を確認した。

| 出典の箇所と文面 | 確認した内容 | 初版への反映案 |
| --- | --- | --- |
| `README.md` L7「1 つの窓口から複数のワーカーへ安全に仕事を振れる」 [原文](https://github.com/suisya-systems/claude-org-ja/blob/5b6a75f2a73cc9157a5bcb37b80ebbc4b3313bde/README.md#L5-L18) | 窓口が分解・割当を担い、人間がタスク選択、公開、重要な設計判断を扱う。 | 人間の受付窓口を統括に集約し、計画と最終成果の判断を人間に求める。 |
| `docs/overview-technical.md` L19–28「Secretary」「Dispatcher」「Curator」「Worker」 [原文](https://github.com/suisya-systems/claude-org-ja/blob/5b6a75f2a73cc9157a5bcb37b80ebbc4b3313bde/docs/overview-technical.md#L19-L28) | 依頼の管理、起動・通信、知見整理、作業担当が分かれている。 | 作業の起動・通信にはOrcaの機能を利用する。知見の蓄積やスキル更新の提案は将来の範囲とする。 |
| `README.md` L84–88「専用の git worktree」 [原文](https://github.com/suisya-systems/claude-org-ja/blob/5b6a75f2a73cc9157a5bcb37b80ebbc4b3313bde/README.md#L77-L88) | タスクごとに作業場所を用意する。 | タスクの変更とブランチを切り分け、依存先が必要とする成果をコミットで指定する。 |
| `docs/overview-technical.md` L31「`.state/state.db`（SQLite）を唯一の source of truth」 [原文](https://github.com/suisya-systems/claude-org-ja/blob/5b6a75f2a73cc9157a5bcb37b80ebbc4b3313bde/docs/overview-technical.md#L30-L40) | 正本を決め、表示用の情報を派生させる。 | 状態と承認の保存元を一つに定め、端末の文章や画面を状態の正本にしない。 |
| `README.md` L101「独立レビュー（`codex`、任意）」 [原文](https://github.com/suisya-systems/claude-org-ja/blob/5b6a75f2a73cc9157a5bcb37b80ebbc4b3313bde/README.md#L96-L103) | 実装とは別のモデルによるレビューは任意。 | この初版では担当セッションを分ける。モデルを分けるかは設定で選べるようにする案とする。 |
| `LICENSE`「MIT License」 [原文](https://github.com/suisya-systems/claude-org-ja/blob/5b6a75f2a73cc9157a5bcb37b80ebbc4b3313bde/LICENSE) | MITライセンスで公開されている。 | 設計上の考え方を参照する。実装コードを取り込む案が出た場合はレビュー時に対象と通知条件を確認する。 |

起動や動作はこの設計作業で実行していない。レビューの必須化、承認と候補コミットの対応付け、再試行の条件は、Orca向けの設計判断として提示する。

## Orca

公開資料と、手元の `orca --version` が `1.4.268` と表示するCLIの読み取り専用ヘルプを確認した。CLI付属ガイドは `orca skills get orchestration --json` の `markdown` で取得できる。公開サイトの版とローカル実行ファイルのソースコミットの対応は未確認。版番号は調査時の観測値として扱う。

| 出典の箇所と文面 | 設計への影響 |
| --- | --- |
| Orca Docs「Orchestration」節「Core model」の「Run — durable namespace and home inbox. Never schedules or places workers.」 [原文](https://orca.dev/docs/cli/orchestration#core-model) | Runと担当の運用はOrcaを使う。計画、実行可能タスクの選択、担当の割り当て判断は `melon` が担う。 |
| 同ページ「Core model」の「Completion authority comes from the active dispatch context.」 [原文](https://orca.dev/docs/cli/orchestration#core-model) | TaskとDispatchで報告元を照合する。完了申告を受けたあと、Gitと報告内容から採用を判断する。 |
| Orca Docs「Worktrees」節「Start-from picker」の「A specific commit SHA.」 [原文](https://orca.dev/docs/model/worktrees#start-from-picker) | 各担当の起点はコミットを特定して指定する。 |
| 同ページ「Shared directories & gitignored files」の「paths materialize from the primary checkout」 [原文](https://orca.dev/docs/model/worktrees#shared-directories--gitignored-files) | フックの実行設定とは別に、共有設定と `.worktreeinclude` の運用を確認する。秘密ファイルを共有・コピーする設定は初版の実行対象外。 |
| `orca worktree create --help` の「`--base-branch <ref>`」「`--branch <name>`」「`--setup run\|skip\|inherit`」 | 作業場所を先に作成し、起点と場所を検証してから担当を起動する。 |
| `orca orchestration worker-start --help` の「`--retry-request <id>` Reissue an earlier request by its ID」 | 既存の起動結果を照合する。同じ操作の再取得に識別子を使う。 |
| `orca orchestration gate-resolve --help` の「`--resolution <text>`」 | 自由記述の回答を受け付ける。コミットへの結び付けと `melon` の承認は独立して保持する。 |

OrcaのRun作成、ワークツリー作成、担当起動、報告の受信、承認は、この設計作業では実行していない。返却JSONと障害時の残存情報は実装工程で安全な検証用リポジトリを使って確認する。公開ソースの所在は [stablyai/orca](https://github.com/stablyai/orca)。
