# language: ja
機能: 定義ディレクトリの初期化・カタログ抽出・起動前バリデーション
  yesand バイナリが任意の定義ディレクトリ（Git 管理不要）を初期化・探索でき、
  不正な定義や契約違反を実行前に確実に検出できること。

  シナリオ: yesand init で運用定義ディレクトリの雛形を生成でき、非 Git ディレクトリでも動作する
    前提 Git リポジトリではない空のディレクトリ "./work-dir" が存在する
    もし "yesand init ./work-dir" を実行する
    ならば "./work-dir" に "AGENTS.md"・"CLAUDE.md"・"config.yaml"（schema_version 付き）および標準ディレクトリ群が生成される
    かつ "yesand validate --dir ./work-dir" が Git リポジトリでなくても成功する

  シナリオ: 定義ディレクトリは --dir ＞ YESAND_DIR ＞ カレントディレクトリの順で解決される
    前提 環境変数 "YESAND_DIR" に "./env-dir" が設定されている
    もし "--dir ./flag-dir" を付けて "yesand catalog" を実行する
    ならば "./flag-dir" の定義が読み込まれる
    もし "--dir" を付けずに "yesand catalog" を実行する
    ならば "./env-dir" の定義が読み込まれる

  シナリオ: 全定義ファイルの先頭 YAML ヘッダのみを一覧抽出できる
    前提 "workflows/"・"steps/"・"workers/"・"agents/" にそれぞれマルチドキュメント YAML の定義ファイルが存在する
    もし "yesand catalog" を実行する
    ならば 各定義ファイルの第 1 ドキュメント（id, kind, name, description, tags, inputs, outputs）のみが出力される
    かつ 第 2 ドキュメントの本体（steps や sandbox の詳細）は出力に含まれない

  シナリオ: workflows から別の workflows を呼び出す定義は起動前検証で拒否される
    前提 ワークフロー "workflows/parent.yaml" に "type: step" かつ "uses: workflows/other" のステップがある
    もし "yesand validate" を実行する
    ならば 検証が失敗する
    かつ "workflows/" の再呼び出しが禁止されている旨のエラーが出力される

  シナリオ: steps 同士の循環参照は起動前検証で拒否される
    前提 "steps/step-a.yaml" が "steps/step-b" を呼び出し、"steps/step-b.yaml" が "steps/step-a" を呼び出す
    もし "yesand validate" を実行する
    ならば 検証が失敗する
    かつ 循環参照が検出された旨のエラーが出力される

  シナリオ: steps が要求するセッションを workflows が提供していない場合は起動前検証で拒否される
    前提 "steps/implement-go.yaml" が "sessions: [implementer]" を要求している
    かつ "workflows/feature-pr.yaml" の "sessions:" に "implementer" が定義されておらず、呼び出し時のマッピングもない
    もし "yesand validate" を実行する
    ならば 検証が失敗する
    かつ 未提供のセッション名 "implementer" を示すエラーが出力される

  シナリオ: type: worker ステップに worker や model を直接記述すると起動前検証で拒否される
    前提 ワークフローまたはステップ内の "type: worker" ステップに "worker:" または "model:" が直接記述されている
    もし "yesand validate" を実行する
    ならば 検証が失敗する
    かつ セッション定義は "workflows/" の "sessions:" に記述する旨のエラーが出力される

  シナリオ: 並列 group に書き込みワーカーを 2 つ以上並べると起動前検証で拒否される
    前提 "execution: parallel" の "group" 内に、worktree への書き込みが許可されたワーカーのステップが 2 つ含まれている
    もし "yesand validate" を実行する
    ならば 検証が失敗する
    かつ 同一 worktree への並列書き込みが禁止されている旨のエラーが出力される

  シナリオ: 並列 group に読み取り専用ワーカーや読み取りコマンドを並べることは許可される
    前提 "execution: parallel" の "group" 内に、書き込み不可（write_allow: []）の検査ワーカー 2 つ、または command ステップ 2 つが含まれている
    もし "yesand validate" を実行する
    ならば 検証が成功する
