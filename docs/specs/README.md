# 仕様テストケース一覧（Gherkin）

本ディレクトリには、要件定義書（[requirements.md](../requirements.md)）および基本設計書（[basic-design.md](../basic-design.md)）で定めた振る舞いを検証するための Gherkin 記法（`# language: ja`）テストケースを機能別に配置する。

| ファイル | 対象領域 |
|---|---|
| [01-catalog-and-validation.feature](01-catalog-and-validation.feature) | 先頭 YAML ヘッダのカタログ抽出、起動前バリデーション（呼び出しルール・循環参照・セッション契約・並列書き込み禁止） |
| [02-workflow-transitions.feature](02-workflow-transitions.feature) | ワークフロー・再利用ステップの状態遷移、入れ子 `group` の集約分岐、構造化戻り値、`max_steps` 上限、`when` スキップ |
| [03-agents-and-fallback.feature](03-agents-and-fallback.feature) | 目的別 `agents/` の優先順試行とフォールバック、非対象エラー時の挙動、ドメイン・プロンプト統合、`model` / `effort` 優先順位 |
| [04-sessions-and-lifecycle.feature](04-sessions-and-lifecycle.feature) | `workflows/` 提供・`steps/` 要求のセッション共有、差し戻し上限と `count_as_retry`、`type: session`（`clear`/`compact`）、コールド再開と `--continue-from`、`yesand close` |
| [05-sandbox-and-security.feature](05-sandbox-and-security.feature) | `nono` 隔離、Orca 標準ソケット通信（`worker_done`/`ask`/`reply`/`escalation`/`send`）、`allowed_diff_paths` 検査、`PATH` ラッパー、サンドボックス `command`、`import-commit`（Git LFS 拒否） |
| [06-dialogue-and-knowledge.feature](06-dialogue-and-knowledge.feature) | 対話での 2 択提案・試行錯誤と採用・実行確定時の限定 Git コミット・Orca プロジェクト自動取得と要約インデックス・縦フロー HTML・キュレーション |
