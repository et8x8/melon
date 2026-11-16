# Melon: Orca 用 AI エージェント・ワークフロープラグイン(プロトタイプ)

YAML で書いたワークフロー(例: Claude Code で実装 → コマンドで Lint → Codex で検証)を、
別リポジトリに新しい git worktree を作って実行する Orca プラグインです。
仕様を固めるためではなく、「Orca の機能でここまで実現できるか」を確かめるための試作です。

## ディレクトリ構成

| パス | 役割 |
| --- | --- |
| `.melon/` | **設定ファイルだけ**を置く場所(ソースコードは置かない) |
| `.melon/workflows/*.melon.yaml` | ワークフロー定義 |
| `.melon/repos.yaml` | 事前登録する実行先リポジトリ |
| `.melon/runs/` | 実行履歴(自動生成。git 管理外) |
| `plugin/` | プラグイン本体(Orca プラグイン) |
| `plugin/src/` | ワーカー(実行エンジン)とサイドバーのパネル |
| `plugin/editor/` | ワークフローを図にするカスタムエディタ |
| `plugin/dist/` | esbuild の成果物(Orca は読み込み時にビルドしないため、コミットする) |
| `test/` | ワークフロー YAML 処理のテスト |
| `devbox.json` | Node.js と esbuild の環境(`devbox run build` / `test` / `typecheck`) |

## セットアップ

Node.js 等はすべて devbox 経由で使います。

```sh
devbox run -- npm install     # 依存(yaml など)を入れる
devbox run build              # plugin/dist/ を生成
devbox run test               # ワークフロー処理のテスト
devbox run typecheck          # 型チェック
orca plugin dev load plugin   # 開発プラグインとして Orca に読み込む(承認が必要)
```

承認では、次の権限が付与されます(`orca plugin inspect plugin` で確認できます)。

- 別の Node.js プロセスでの自前コード実行(ユーザー権限。`orca` CLI の実行に使う)
- デスクトップ通知(`notifications:show`)
- 自プラグインの設定の読み書き(`settings:own`)

## ワークフロー YAML

```yaml
name: implement-lint-verify
description: Claude Code で実装し、コマンドで確認し、Codex で検証する
target: melon            # 実行先。repos.yaml の名前、または Orca 登録済みリポジトリの表示名
inputs:                  # 省略可。${inputs.キー} でプロンプトやコマンドに埋め込める
  task: hello.txt というファイルを作ってください
steps:                   # 上から順に実行する
  - id: implement
    type: agent          # AI エージェントを起動し、完了(または回答待ち)を監視する
    agent: claude
    prompt: ${inputs.task}
  - id: lint
    type: command        # シェルコマンド。終了コードが 0 以外なら失敗として中断
    run: test -f hello.txt
  - id: verify
    type: agent
    agent: codex
    prompt: hello.txt を確認して OK とだけ答えてください
```

ファイル名は `*.melon.yaml` にします(カスタムエディタがこの拡張子に反応します)。
サンプルは `.melon/workflows/` にあります。

## 実行先リポジトリ

実行先(`target`)は次の順で解決します。

1. `.melon/repos.yaml` に事前登録した名前(パスは `.melon` からの相対でも絶対でも可)
2. Orca に登録済みのリポジトリの表示名(`orca repo list` の一覧)

どちらの場合も、リポジトリが Orca に登録済みである必要があります。
未登録のリポジトリを勝手に Orca へ登録することはせず、エラーで `orca repo add` を案内します。
パネルの「実行先リポジトリ」で、実行ごとに上書きもできます。

## 実行の流れ

1. `orca worktree create` で実行先リポジトリに専用の worktree を作る(`melon-<名前>-<時刻>`)
2. ステップを順に実行する
   - `agent`: `orca agent launch --surface terminal` で起動し、`orca worktree ps` の状態を 3 秒間隔で監視する
   - `command`: ターミナルでコマンドを実行し、終了コードをファイル経由で受け取る
3. 各ステップが終わったら、そのステップのターミナルを自動で閉じる
4. worktree は残す(結果の確認用。不要なら `orca worktree rm`)

### 回答待ちの通知

エージェントが `AskUserQuestion` や権限確認などで止まると(Orca 上の状態が `waiting`/`blocked`)、次を行います。

- デスクトップ通知を出す
- 該当 worktree に未読マークを付ける(サイドバーで目立つ)
- ステータスバーの表示を「Melon: 回答待ち N」に変え、パネルに警告を出す
- ユーザーが回答して再開すると、実行中の表示に戻る

## ワークフローの可視化(調査結果)

Orca のプラグインで YAML を図にする方法を、同梱のプラグイン開発リファレンスで調べました。

| 方法 | 評価 |
| --- | --- |
| **カスタムエディタ**(`contributes.customEditors`)で YAML を SVG 描画 | **採用。** `*.melon.yaml` を開くと、Source と並んで「フロー図」に切り替えられる。ファイルの外部変更にも追従する。HTML/SVG が自由に書ける |
| 独自 HTML パネル(`ui: "html"`)で SVG 描画 | 可能。ただしワークフローのファイルと結び付かず、パネルを開いて選ぶ必要がある |
| components パネル(`ui: "components"`) | 図は描けない。`Tree`/`Table`/`Badge` で一覧表示はできる(実行状況の表示には採用) |
| Mermaid などの描画ライブラリ | 外部ネットワークが使えず、`import` も相対パスのみ。ESM を同梱すれば理論上は可能(今回は未採用) |

採用した方式の制約は次のとおりです。

- 外部ライブラリは esbuild で `plugin/dist/editor.js` に同梱する(ビルドなしで読み込まれるため)
- 現在は読み取り専用の直列図。分岐や並列、実行状況の重ね描きは未対応
- `orca plugin shot local.melon --editor <ファイル>` で、実際の描画を画像として確認できる

参照元は Orca 同梱のリファレンス(`orca skills get orca-plugin-authoring`)で、Web 調査は行っていません。

## 動作確認の結果(自リポジトリの worktree のみ使用)

実機の Orca(1.4.258)で、`melon` リポジトリ自身に worktree を作って確認しました。他のリポジトリは変更していません。

- `implement-lint-verify`: Claude 実装 → コマンド → Codex 検証がすべて成功。終了後、ターミナルは既定の `Terminal 1` だけが残った
- `ask-user`: Claude の `AskUserQuestion` で回答待ちを検知。`orca terminal send` で回答すると再開して完了し、`color.txt` に回答が書かれた
  - ステータスバーが「Melon: 回答待ち 1」(警告色)になることを `orca plugin shot local.melon --status-bar` の画像で確認
  - デスクトップ通知は、ワーカーのログ(`通知を配信: ...`)で Orca が `delivered: true` を返したことを確認
  - worktree の未読マークは立つが、Orca 自身も回答待ちで立てるため、プラグインの効果としては切り分けていない
- `repos.yaml` の事前登録: 一時的に 2 件を書いて確認。Orca 登録済みのパスは `inOrca: true`、未登録のパスは `inOrca: false`(パネルでは選択不可)
- `orca plugin validate` / `check` 成功、`devbox run test`(4 件)成功、`devbox run typecheck` 成功
- パネルとカスタムエディタは `orca plugin shot` の画像で表示を確認
- 試験用の worktree とブランチは、確認後にすべて削除済み

### 未検証

- 人が Orca の画面で、回答待ちのエージェントのタブを開いて回答できるか。試験では `orca terminal send` で回答した。
  回答待ちの間、`orca terminal list --include-visual-layouts` のタブ一覧には `Terminal 1` しか載らず、エージェントのターミナルはタブとして現れなかった
  (その worktree を画面で開いていなかったため、画面を開けば現れる可能性があるが未確認)
- パネルの「実行」ボタンからの実行。試験は `orca plugin dev request` で同じ処理を呼んで行った

## 既知の制約・今後の課題

- ステップは直列のみ。分岐、並列、失敗時の継続、ステップ間の出力受け渡しは未対応
- 実行の中断(キャンセル)機能がない
- Codex は `worktree ps` にプロンプトを記録しないため、完了は「起動後に `done` へ遷移したか」で判定している。ごく短い応答で、状態の遷移を取りこぼす可能性は残る
- エージェント起動時に返るターミナルのハンドルは後で `terminal_handle_stale` になることがある。そのため、起動直後に `terminal show` で `ptyId` を控え、閉じる直前に `terminal list` から現在のハンドルを引き直している(閉じるのはそのステップ自身のターミナルだけ)。
  Orca の CLI にタブ ID を指定して閉じる手段はない(`--tab` はタブごと閉じるモードの指定)
- 回答待ちの検知は Orca の状態遷移に依存している。確認したのは Claude の `AskUserQuestion` のみで、Codex の確認待ちは未検証
- ワーカーの再起動(ファイル保存など)で実行中の監視は止まる。履歴は再読み込み時に「失敗」扱いにする
- タブの強調は、未読マークと Orca 自身のサイドバー状態に任せている(タブの前面化はユーザーの作業を妨げるため行わない)
