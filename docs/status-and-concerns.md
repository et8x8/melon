# 実装状況・未実装内容・懸念点まとめ

本書は、Go 実装と仕様書（[requirements.md](requirements.md)・[basic-design.md](basic-design.md)・[yaml-reference.md](yaml-reference.md)・[specs/](specs/README.md)）を突き合わせた結果として、未実装項目・既知の制約・実環境未確認項目・運用上の注意点を整理したものである。

---

## 1. 未実装・部分実装の内容

### 1.1 仕様（Gherkin）と実装の差分

* **主要仕様（実装済み）** — Go 単一バイナリ `yesand`（`spf13/cobra`）・定義スナップショット凍結・`os.Root` 安全読み込み・Orca 標準ソケット通信・`yesand close` 順序・確認用 HTML の `sessions` 一覧表・`config.yaml` の `nono.enabled` 切替・`orca.runtime_file` によるソケット個別許可・OS 別 `orca.sandbox_read_paths`・Orca 連携プロジェクト自動取得とローカル要約インデックス（`.state/projects-index/`・世代検証付き更新）・Docker リモート構成（`orca-yesand`＋`dind` サイドカー・`machine-id` 永続化・`name: yesand`）を含め、主要仕様は実装済み。

### 1.2 同梱の定義ファイル・CLI アダプタの不足

* **PR 継続修正用の同梱テンプレート**: [04-sessions-and-lifecycle.feature](specs/04-sessions-and-lifecycle.feature) で例示した `workflows/revise-pr.yaml` および `steps/fix-review.yaml` は `yesand init` テンプレート未同梱（`--continue-from` や名前付きセッション再利用の仕組み自体は実装済み）。
* **CLI アダプタの対応範囲**: 同梱アダプタは `claude`・`codex`・`opencode` の 3 種（`pi` は未定義、`opencode` は実機未検証）。

### 1.3 将来拡張・未実装の機能

* **Orca Bots 連携**: Slack / GitHub Issue / 定期実行からの起動入口（仕様上も将来拡張）。
* **PR 状態に応じた自動クリーンアップ**: 現在は `yesand close <run-id>` の手動実行のみ。
* **`secrets_proxy`（`nono` ファントムトークン）の同梱設定**: `worker.yaml` の設定に応じて `nono` プロファイルへ `credentials` を出力する仕組みはある（`nono 0.82` の `network.credentials` 形式との一致は確認済み）が、テンプレート `config.yaml` の `clis.*.credentials` が空のため、同梱設定のままでは効果がない（実 API キーを用いたプロキシ注入の動作は未検証）。
* **Orca 側の報告専用・制限付き経路**: [basic-design.md](basic-design.md) §9 の将来課題（Orca 側の機能追加が前提）。

---

## 2. セキュリティ上の既知の弱点・制約

| 項目 | 内容（事実） | 影響範囲（評価） |
|---|---|---|
| **Orca ソケット許可によるサンドボックス脱出リスク（許容済みトレードオフ）** | Orca 標準の `orca orchestration` 通信を使うため、`nono` サンドボックス内から Orca のローカルソケットおよび `orca-runtime.json` へのアクセスを許可する。 | 理論上、ワーカーが `orca terminal create --command ...` でサンドボックス外のターミナルを作成できる。Orca の仕様変更で壊れないことを優先し既知制約として許容する（将来 Orca 側で報告専用ソケットが提供されたら移行）。 |
| **`import-commit` の変換ファイル非対応** | `import-commit` は検証済みツリーとのバイト列完全一致のみを取り込むため、Git フィルター（Git LFS 等）に加えて改行コード正規化（`autocrlf` / `text=auto` 等）で変換されるファイルも拒否する。 | 改行正規化や Git LFS が有効な対象リポジトリでは取り込みに失敗する（当面非対応）。 |
| **`publish-pr` のリモート競合** | リモート先端確認から PR 作成までの間に第三者がブランチを更新する余地がある。作成後にも先端を照合して不一致なら失敗にするが、作成済み PR は残る（PR 先リポジトリの照合も未実施）。 | ワーカーは push 権限も認証も持たないため、リモートへ push できる第三者がいる場合に限られる。 |
| **`PATH` ラッパーの回避可能性** | 環境変数で効くためワーカー側で外せる（仕様どおり「誤操作防止のソフトガード」扱い）。 | `git push` 等の実効防御は `nono` の通信許可リストと認証情報非渡しで担保。 |
| **`unavailable_patterns` の画面依存** | レートリミット等の利用不可判定をターミナル画面表示で行うため、ワーカーが意図的に一致文字列を出力すると次候補へ切り替えられる。 | 同一 worktree で別候補へ引き継がれるのみ（切り替え前に停止確認と `allowed_diff_paths` 検査を実施）。 |
| **`context_usage_percent` の偽装余地** | 算出元のログはワーカーが書き込める隔離ディレクトリ内にあるため、値を偽装できる。 | 影響は `compact` ステップが発動するかどうかに限られる。 |
| **Linux `nono` 既定グループによる `/tmp` 書き込み許可** | Linux 版 `nono` の既定グループ（`system_write_linux`）は `/tmp` への書き込みを常に許可する。 | 同一ホスト／コンテナ上で稼働するワーカー同士が `/tmp` を介してファイルをやり取りできる（既知の制約として許容）。 |
| **Docker 構成の `dind` クライアント鍵による管理権限露出（CWE-269）** | `orca-yesand` に読み取り専用マウントした `/certs/client` のクライアント鍵を読めるプロセス（エージェント、および Orca ソケット経由の既知制約によりサンドボックス内ワーカーも間接的に）は、特権 `dind` デーモン全体の管理権限を持つ。 | 共有 `workspaces` 全体の改変や Docker ホスト（VM 等）からの隔離破りにつながり得る。公式 `docker:dind` サイドカー構成における既知の前提として許容（`orca-yesand` 側は `no-new-privileges:true` で setuid 昇格を遮断）。利用者・ワーカー間で Docker 権限を分離する場合は別要件として検討する。 |
| **Docker ビルド時の公式インストーラ未固定取得（CWE-494）** | `nono`・`chezmoi`・`devbox`・`codex`・`rtk`・Nix 等は公式のインストールスクリプトを未固定 URL から取得して実行している。 | 上流配布元が侵害された場合の供給網リスクが残る。全インストーラ共通の課題であり、固定化する場合はコミット／ダイジェストを `ARG` で管理する方針へ統一する。 |
| **Docker 起動時のシェルによる `PUID`/`PGID` 所有権付け替えの TOCTOU（許容済み既知制約）** | `entrypoint.sh` は依存ランタイムを増やさず（Python・Go 非依存）、bash＋Ubuntu 標準コマンド（`find -P -xdev`・`chown -h` 等）で起動時にボリューム所有権を付け替える。 | 確認から `chown` までの理論上の競合（TOCTOU）が残る（`restart: unless-stopped` による自動再起動時を含む）が、コンテナは長時間稼働が基本であり、追加ランタイム依存を避ける方針を優先して既知制約として許容する。 |

---

## 3. 実環境で未確認の項目（ユーザー環境での検証が必要）

Linux（Landlock V8・実 `nono 0.82.0`）環境では、`nono` 内からの Orca 疎通（`orca agent list`）・パス／通信制限・プロファイル互換性・ワーカー起動コマンド（`env -i`＋PATH shim＋`nono`）の統合動作を確認済みである。以下は引き続き実機未確認の項目である。

### 3.1 `nono` サンドボックス関連
* **前面プロセスが `nono` の状態での Orca エージェント認識（[basic-design.md](basic-design.md) §9-1 の PoC）**: 本物の CLI でワーカーを起動した状態で Orca がエージェントを認識できるかは未確認。
* `nono` 内での各 CLI の実認証（Claude Code の OAuth / Keychain、Codex の `auth.json`）、`secrets_proxy` による実 API キー注入、および Go ツールチェーン実行。

### 3.2 OS 互換性（Linux）
* Linux での `orca-ide` 解決は実機未確認（Linux Landlock での `nono` プロファイル互換性・Orca 疎通は確認済み）。

### 3.3 各 CLI・外部ツールの実機挙動
* `yesand` からの各エージェント CLI（Claude Code・Codex・opencode）の実機起動・`--resume` 再開・`unavailable_patterns` の実表示照合・`clis.claude.context_windows` のモデル別正確な値。
* `yesand` からの `orca worktree create` / `rm --worktree identity:<key>`、`git push`・`gh pr create`・`gh pr merge --auto` の実機実行。

---

## 4. 運用上の注意点（ハマりどころ）

* **質問回答の重複配送（軽微なエッジケース）**: 質問への回答を Orca が受け付けた直後、ランタイムが記録を書き込む前に中断すると、再開時に同じ回答がもう一度届くことがある。
* **`worker_done` なしの停止通知**: ワーカーが `worker_done` を送らずにターンを終えた場合、「Worker stopped without reporting」通知が届く（ランタイム側で処理）。
* **ターン終了通知欠落時の待機**: サンドボックス内 CLI のフックが Orca へ届かない場合、レートリミット等の検知は約 1 分ごとの画面ポーリングに依存する。無報告停止時は催促後にステップタイムアウト（既定 120 分）まで待機する。
* **`.state/` の蓄積と異常終了時の手動復旧**:
  * `yesand close` が消すのはセッション状態と worktree のみで、`.state/runs/` の実行ログと Orca 側の Run レコードは残る。
  * 継続実行や片付けが異常終了すると `.state/locks/<ID>.lock` が残る（メッセージに従い手動削除が必要）。
  * ワーカー停止を確認できないと状態ファイルに `stopUnconfirmed` が残り、その実行からの継続・片付けがロックされる（Orca 上でターミナルを閉じ、状態ファイルを手動修正する必要あり。解除コマンドは未実装）。
* **実環境テストのコスト**: `devbox run test:integration` は実行のたびに Orca タブを開き Claude Code 利用料が発生する（1 回 2〜3 分、干渉防止のため `--test-concurrency=1` で直列実行）。

---

## 5. 将来の保守コスト・設計上の注意点

* **CLI 非公開内部仕様への依存**: 会話ログ形式（Claude Code `projects/*.jsonl`、Codex `rollout-*.jsonl`）、起動引数（`--session-id` / `--resume` / `resume <id>`）、利用不可画面表示はいずれも非公開または変動し得る仕様であり、CLI 更新時に「使用率が `null` になる・再開できない・フォールバックが効かない」形で静かに劣化する可能性がある。CLI 更新時は実環境テストでの確認運用が望ましい。
* **Orca のエージェント認識仕様への依存**: Orca はターミナルのタイトルでエージェントを判定しているため、Orca 側の判定仕様が変わると初回 `worker-start --terminal` も影響を受ける可能性がある（完了済みワーカーの再利用は新規ターミナル起動で統一している）。
* **Orca CLI の JSON 応答形式への依存**: ランタイムは寛容に探索し生応答を `.state/runs/<ID>/orca-receipts/` に保存しているが、Orca の仕様変更で動かなくなる可能性がある。
* **Go バイナリのビルド・配置運用**: ソース改ざん耐性を高めるため Go 言語のコンパイル済みバイナリとして運用する。`cmd/`・`internal/` の実装変更時はビルドとテストを通したバイナリを更新する手順を整備する必要がある。
