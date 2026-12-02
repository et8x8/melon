# language: ja
機能: 対話によるワークフロー提案・採用・Git 更新・プロジェクト要約インデックスと自己改善ループ
  司令塔が既存ワークフローのそのまま利用またはベース加工を提案し、縦フロー HTML で確認を得て実行確定分だけ Git コミットできること。
  また、Orca 管理プロジェクトの自動取得とローカル要約インデックスの非同期更新、および学びのキュレーションが行えること。

  シナリオ: 対話では既存ワークフローのそのまま利用またはベース加工を提案し、縦フロー HTML と入力パラメータを確認してから実行する
    前提 運用定義ディレクトリに既存の "workflows/"・"steps/"・"workers/"・"agents/" が配置されている
    もし ユーザーが司令塔へ作業目的を伝える
    ならば 司令塔は "yesand catalog" で先頭 YAML ヘッダを読み込む
    かつ 既存ワークフローをそのまま使う提案（「このワークフローで実行しますか？」）または既存をベースに別名加工した提案（「このワークフローを以下のように加工して実行するのはいかがですか？」と変更点の説明）を行う
    かつ 既存ワークフローを無断で上書きしない
    かつ "yesand render" で確認用の縦フロー HTML を生成し、入力パラメータ（inputs）とともにユーザーへ提示する
    かつ ユーザーの承認を得るまで "yesand run" を実行しない

  シナリオ: 承認により実行ワークフローが確定したら、確定した定義ファイルだけ自動で Git コミットし push 方針は config.local.yaml に従う
    前提 運用定義ディレクトリ自身が Git リポジトリのルートである
    かつ 会話内で実行予定のワークフロー "workflows/feature-custom.yaml" と未確定の試行ワークフロー "workflows/draft-other.yaml" が作成されている
    もし 初回対話時にユーザーが "config.local.yaml"（通常ファイルかつ Git 未追跡）の Git 更新方針（既定: コミットのみ・push しない）を確認済みで、"feature-custom" の実行を承認する
    ならば 司令塔は "workflows/feature-custom.yaml" とその依存定義ファイルの未コミット差分だけを明示指定してコミットし、"workflows/draft-other.yaml" はコミットに含めない
    かつ "config.local.yaml" の "git.auto_push" が "false" の場合は push しない
    かつ "git.auto_push" が "true" の場合は承認済みの "git.push_urls" 一致を検証したうえで、作成したコミット SHA を固定して push する

  シナリオ: Orca 管理プロジェクトを自動取得し、ローカル要約インデックスの鮮度判定と世代検証付き丸投げ更新を行う
    前提 Orca に Git リポジトリが登録されており、手動のプロジェクト登録ファイルは存在しない
    もし "yesand projects list --json" を実行する
    ならば "orca repo list --json" から対象プロジェクト一覧が取得され、".state/projects-index/" の要約・"stale"・"stale_reason"・"refresh_token" が結合して返る
    もし 外部プロジェクトを対象にした "yesand run" が成功完了する
    ならば 対象プロジェクトのインデックスに "needs_refresh: true"（世代加算）が記録され、標準出力 JSON の "project_index" で通知される
    もし 司令塔が対話時・ワークフロー完了後・または任意の判断で要約更新エージェントを起動する
    ならば 更新エージェントは "--token <refresh_token>" 付きで "yesand projects update" を実行し、世代が古ければ上書きせず失敗（終了コード 1）する
    かつ 司令塔は更新エージェントの結果を待たずに丸投げ（fire-and-forget）し、対話を止めずに続行する

  シナリオ: 確認用 HTML にワークフローの構造・セッション・分岐が縦フローで出力される
    前提 "workflows/feature-pr.yaml" に "sessions:"・"inputs:"・"steps:"（入れ子 group や transitions を含む）が定義されている
    もし "yesand render feature-pr --input project=my-app --out <path>" を実行する
    ならば 縦に流れる HTML ファイルが生成され、セッション一覧・入力パラメータ・各ステップの遷移条件が確認できる

  シナリオ: ワーカーが残した生の学びが閾値を超えるとキュレーションを提案し、承認後にのみ定義を更新する
    前提 ワーカー完了時に "learnings.md" が "knowledge/raw/" へ取り込まれる
    もし "knowledge/raw/" の件数が設定された閾値を超える
    ならば 実行終了時にキュレーション（"curate-knowledge"）の実行が提案される
    もし キュレーターが起動される
    ならば 書き込み範囲が "knowledge/" 配下に制限された状態で "knowledge/curated/" へ知見を整理し、改善案を "knowledge/proposals/" へ出力する
    かつ ユーザーの承認なしに "workers/"・"workflows/"・"steps/"・"agents/"・"prompts/" を直接書き換えない
