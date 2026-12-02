# language: ja
機能: 目的別エージェント定義と複数候補フォールバック
  agents/ に優先順の複数エージェント候補を定義し、レートリミットや障害時に
  同じ worktree を維持したまま次候補へ自動フォールバックできること。

  シナリオ: 第 1 候補がレートリミットや API 障害で実行不可のとき第 2 候補へ自動フォールバックする
    前提 "agents/coder.yaml" の "candidates" に第 1 候補 "claude" と第 2 候補 "codex" が定義されている
    かつ ワーカー "go-programmer" が "agent: agents/coder" を参照している
    もし 第 1 候補の実行中にレートリミットまたは API 障害が発生する
    ならば ランタイムは第 1 候補の停止と変更許可パスを確認したうえで、同一 worktree を維持して第 2 候補 "codex" を起動する
    かつ 第 2 候補の実行時には "codex" 側の "network_allow_domains" がワーカーの sandbox にマージされ、"codex" 側の "prompts" が末尾に連結される

  シナリオ: タスク失敗や allowed_diff_paths 違反ではフォールバックせず通常失敗とする
    前提 "agents/coder.yaml" に複数の候補が定義されている
    もし 第 1 候補が正常動作したうえでタスク失敗を報告する、または許可範囲外のファイルを変更する
    ならば 第 2 候補へのフォールバックは行わず、当該ステップを "failure" としてワークフローの "on_failure" へ渡す

  シナリオ: 全候補が利用不可だった場合は試行履歴を残してステップ失敗となる
    前提 "agents/coder.yaml" の全候補が CLI 未導入または障害で利用できない
    もし ワーカーステップを実行する
    ならば 全候補の試行履歴と最後のエラー理由が記録され、ステップは "failure" となる

  シナリオ: model と effort の優先順位が適用され、第 2 候補以降は候補自身の値を使う
    前提 "agents/coder.yaml" の第 1 候補が "claude (sonnet)"、第 2 候補が "claude (haiku)" である
    かつ "workflows/feature-pr.yaml" の "sessions.implementer" で "model: claude-opus-4-6" と "effort: high" が指定されている
    もし 第 1 候補を起動する
    ならば "sessions.implementer" の上書きが優先され "claude-opus-4-6" / "high" で起動する
    もし 第 1 候補がレートリミットで失敗し第 2 候補へフォールバックする
    ならば 同一 CLI であっても上書きは引き継がず、第 2 候補自身の "model" / "effort" で起動する

  シナリオ: effort 非対応の CLI またはモデルに effort が指定された場合はクラッシュせず警告して無視する
    前提 対象 CLI またはモデルが "effort" オプションに非対応である
    かつ "sessions.implementer" に "effort: high" が指定されている
    もし ワーカーを起動する
    ならば 警告ログが出力され、"effort" 引数を省略して起動が継続される

  シナリオ: 単一エージェントのインライン直接指定も動作する
    前提 ワーカー "code-inspector" の "agent:" に "{ cli: codex, model: gpt-5.4, effort: high }" が直接記述されている
    もし そのワーカーを含むワークフローを実行する
    ならば 指定された CLI・モデル・effort とワーカー自身の "sandbox.network_allow_domains" で起動される
