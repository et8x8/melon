# 08. Git の扱い

## 原則

- 基準ブランチ、および利用者のほかのブランチとワークツリーには一切触れない(REQ-207)。
- Pod が作るブランチは `pod/<実行ID>/` で始め、ワークツリーの名前は `pod-<実行ID>-` で始める。
- push、プルリクエストの作成、リモートの操作(`fetch` を含む)はしない。
- 実装担当は自分の作業ブランチにだけ commit する。統合ブランチへのマージは `podctl` コマンドだけが行う。統括とレビュー担当は commit しない。
- ブランチとワークツリーは自動で削除しない。不要になったものは人間が消す(Orca の画面、または `orca worktree rm` コマンド)。
- ワークツリーは Orca の `orca worktree create` コマンドで作り、`git worktree add` は使わない(Orca が管理するワークツリーにするため)。
- Git のコマンドは `child_process.execFile("git", ["-C", <ワークツリー>, ...])` で実行し、シェルを通さない。

## ブランチとワークツリー

```mermaid
gitGraph
  commit id: "基準コミット"
  branch pod/r1/integration
  checkout pod/r1/integration
  branch pod/r1/t1-a1
  checkout pod/r1/t1-a1
  commit id: "t1 の変更"
  checkout pod/r1/integration
  branch pod/r1/t2-a1
  checkout pod/r1/t2-a1
  commit id: "t2 の変更"
  checkout pod/r1/integration
  merge pod/r1/t1-a1 id: "t1 を統合"
  merge pod/r1/t2-a1 id: "t2 を統合(c1)"
  branch pod/r1/f1-a1
  checkout pod/r1/f1-a1
  commit id: "所見 F1 の修正"
  checkout pod/r1/integration
  merge pod/r1/f1-a1 id: "f1 を統合(c2)"
```

図の `r1` は実行 ID を短く書いたものです。c1、c2 は成果候補のコミットです。

### 名前の規則

| もの | ブランチ | ワークツリーの名前(`--name`) | 起点 | 親のワークツリー |
| --- | --- | --- | --- | --- |
| 統合 | `pod/<実行ID>/integration` | `pod-<実行ID>-int` | 基準コミット | なし(`--no-parent`) |
| タスクの試行 | `pod/<実行ID>/<タスクのキー>-a<番号>` | `pod-<実行ID>-<タスクのキー>-a<番号>` | 統合ブランチの先頭(`--continue` のときは前回の作業ブランチの先頭) | 統合用ワークツリー |
| レビューの試行 | `pod/<実行ID>/review-<成果候補ID>-a<番号>` | `pod-<実行ID>-rv-<成果候補ID>-a<番号>` | 成果候補のコミット | 統合用ワークツリー |

- `--base-branch` にはブランチ名ではなくコミット(40 桁)を渡す。起点を固定するため(事前検証 S5 で、コミットを渡せることを確かめる)。
- 作る前に、同じ名前のブランチがないことを `git show-ref --verify --quiet refs/heads/<ブランチ>` で確かめる。あれば、それが記録上の試行のものなら再利用し([09-failure-recovery.md](09-failure-recovery.md))、そうでなければエラー `git_error`(「同じ名前のブランチがすでにある」)にする。

### 統合用ワークツリーの作成(実行の作成時)

```text
orca worktree create --repo path:<リポジトリ> --name pod-<実行ID>-int --branch pod/<実行ID>/integration --base-branch <基準コミット> --no-parent --setup <worktreeSetup> --agent <統括のエージェント> --prompt <統括の指示書> [--model <モデル> [--effort <強さ>]] --json
```

ワークツリーの作成と統括の起動を 1 回で行います。統括の指示書が `--prompt` に入らない長さの場合の扱いは、事前検証 S3 の結果で決めます。

## 試行の検査

タスクの試行の `worker_done`(`outcome` が `succeeded`)を受け取ったら、`podctl next` は次をすべて検査します。1 つでも当たれば試行は `rejected` になり、当たったものをすべて `inspection.problems` に記録します。

| # | 検査 | 方法 | 当たったときの `EndReason` |
| --- | --- | --- | --- |
| 1 | 報告の JSON が形式に合い、実行 ID・タスクのキー・試行の番号が一致する | [03-roles.md](03-roles.md) の「報告の受け取り方」 | `report_invalid` |
| 2 | ワークツリーが作業ブランチを取り出している | `git -C <WT> symbolic-ref --short HEAD` が作業ブランチ | `branch_moved` |
| 3 | 作業ブランチが起点から続いている | `git merge-base --is-ancestor <起点> <作業ブランチの先頭>` が成功 | `branch_moved` |
| 4 | commit が 1 つ以上ある | `git rev-list --count <起点>..<作業ブランチの先頭>` が 1 以上 | `no_commits` |
| 5 | 未 commit の変更がない | `git -C <WT> status --porcelain --untracked-files=all` が空(`.gitignore` で無視されるファイルは対象外) | `dirty_worktree` |
| 6 | 変更したファイルがすべて変更範囲の中 | `git diff --name-only --no-renames <統合ブランチの先頭>...<作業ブランチの先頭>`(3 点。2 つの分岐点からの差分)の各パスが、タスクの変更範囲のどれかの glob に一致する | `scope_violation` |
| 7 | 報告の `headCommit` が作業ブランチの先頭と一致する | 文字列の比較 | `report_mismatch` |

- 検査 6 の glob の一致は picomatch(`dot: true`)で判定する。削除したファイルも対象。
- 検査 6 で差分の起点を「起点のコミット」ではなく「統合ブランチの先頭との分岐点」にするのは、競合の解消のために統合ブランチをマージした試行で、統合ブランチ側の変更を担当の変更と数えないため。通常の試行では、分岐点は起点のコミットと同じになる。
- 報告の `changedFiles` と実際の差分の食い違いは、拒否の理由にせず、`inspection` に両方を記録するだけにする。
- 検査に通ったら、続けて統合を行う。

## 統合

1. 統合用ワークツリーを確かめる。HEAD が統合ブランチを取り出していて、先頭が `run.integration.headCommit` と一致し、追跡対象のファイルに未 commit の変更がない(`git status --porcelain --untracked-files=no` が空)こと。満たさなければ、試行は `running` のままにして回収を中断し、判断待ち(`failure`、要約「統合用ワークツリーに Pod 以外の変更がある」)を開き、`leadTodo` に `integration_dirty`(人間に報告して指示を待つ)を出す。
2. `git -C <統合用WT> merge --no-ff --no-edit -m "pod: <タスクのキー> <タイトル>(<試行ID>)" <作業ブランチの先頭のコミット>` を実行する。ブランチ名ではなくコミットを渡し、検査したものと同じ内容をマージする。
3. 競合したら、`git diff --name-only --diff-filter=U` で競合したファイルを記録し、`git merge --abort` を実行する。試行を `rejected`(`merge_conflict`)にする。統括は `podctl task retry --continue` で、前回の変更を活かしつつ統合ブランチの先頭から作り直させる(指示書に競合したファイルが入る)。
4. 成功したら、統合ブランチの新しい先頭を `run.integration.headCommit` とタスクの `mergedCommit` に記録し、試行を `accepted`、タスクを `merged` にする。

`--continue` の試行の起点は前回の作業ブランチの先頭なので、統合ブランチの最新の変更を含みません。競合の解消には統合ブランチの最新の内容が必要なため、`merge_conflict` のやり直しで `--continue` を指定した場合は、新しい作業ブランチを前回の作業ブランチの先頭から作ったうえで、指示書に「最初に `git merge <統合ブランチの先頭のコミット>` を実行して競合を解消し、commit すること」を加えます。このとき、検査 3 の「起点」は前回の作業ブランチの先頭とし、マージのコミットを許します。

コミットの作者は、対象リポジトリの Git の設定(`user.name`、`user.email`)を使います。設定がなくて失敗した場合は `git_error` として判断待ちにします。

## レビューの試行の検査

レビューの試行の `worker_done`(`outcome` が `succeeded`)を受け取ったら、次を検査します。当たれば試行は `rejected` になります。

| # | 検査 | 当たったときの `EndReason` |
| --- | --- | --- |
| 1 | 報告の JSON が形式に合い、実行 ID・成果候補 ID・成果候補のコミットが一致する | `report_invalid` |
| 2 | レビュー用ワークツリーの HEAD が成果候補のコミットのまま(`git rev-parse HEAD`) | `review_modified` |
| 3 | 追跡対象のファイルに変更がない(`git status --porcelain --untracked-files=no` が空) | `review_modified` |

レビュー担当が検証のために作った追跡対象外のファイルは問題にしません。

## 検証

検証コマンドは、統合用ワークツリーで、成果候補のコミットを取り出した状態で実行します([06-podctl-cli.md](06-podctl-cli.md) の `podctl verify-runner`)。検証の後、追跡対象のファイルが変わっていたら検証は失敗とします。追跡対象外のファイル(ビルドの出力など)は問題にしません。

## 引き渡し

実行が完了すると、統合ブランチ `pod/<実行ID>/integration` の先頭が、承認された成果候補のコミットです。Pod パネルは、取り込み方の例として次を表示します。

```text
git switch <基準ブランチ>
git merge --no-ff pod/<実行ID>/integration
```

完了後のブランチとワークツリーは残ります。Pod パネルの完了した実行の詳細に、Pod が作ったワークツリーの一覧(名前とパス)を表示し、人間が不要なものを消せるようにします。削除の操作そのものは初版の範囲外です。
