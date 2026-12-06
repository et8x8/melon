# language: ja
機能: 名前付きセッションの共有・制御・完了後の継続実行と片付け
  workflows/ で提供し steps/ で要求するセッションを複数ステップ間で矛盾なく共有でき、
  会話のクリア・圧縮および完了後の継続修正と安全な片付けが行えること。

  シナリオ: 複数の再利用ステップを跨いで同じ名前付きセッションを共有できる
    前提 "workflows/feature-pr.yaml" の "sessions:" に "implementer"（worker: go-programmer, max_retries: 3）が定義されている
    かつ "steps/implement-go.yaml" と "steps/fix-review.yaml" がどちらも "sessions: [implementer]" を要求している
    もし "implement-go" の実行後に "fix-review" を実行する
    ならば 両ステップは同一の AI セッション（同じ CLI セッション ID）へ指示を送信する

  シナリオ: 呼び出し側の sessions マッピングで同じ再利用ステップを別セッションへ割り当てられる
    前提 "workflows/multi.yaml" の "sessions:" に "backend-implementer" と "api-implementer" が定義されている
    かつ "type: step" で "uses: steps/implement-go" に "sessions: { implementer: backend-implementer }" を指定する
    もし ワークフローを実行する
    ならば "steps/implement-go" 内の "session: implementer" は "backend-implementer" として実行される

  シナリオ: セッションの max_retries と count_as_retry: false が正しく計上される
    前提 "sessions.implementer" に "max_retries: 2" が設定されている
    もし 初回実行のあとに "count_as_retry: false" の追加指示ステップを 1 回実行する
    ならば 差し戻し回数は 0 のままであり、上限には計上されない
    もし 続けて通常の差し戻し（"count_as_retry: true"）を 3 回試みる
    ならば 3 回目の差し戻しで上限（2 回）を超過し、強制的に失敗終了する

  シナリオ: type: session の compact で要約メモを生成し次回起動時に自動注入する
    前提 セッション "implementer" が既に存在し、"sessions.implementer.idle_minutes" が 60 以上である
    かつ "type: session"（"action: compact"、"when: sessions.implementer.idle_minutes >= 60"）が定義されている
    もし そのステップに到達する
    ならば 現在のセッションへ引き継ぎメモ（"handover.md"）を書き出させ、CLI セッション ID をリセットする
    かつ 次回 "session: implementer" を実行するとき、新品セッションのプロンプト先頭へ "handover.md" が自動注入される

  シナリオ: type: session の clear でセッション ID と要約メモを完全に破棄する
    前提 セッション "implementer" とその "handover.md" が存在する
    もし "type: session"（"action: clear"）を実行する
    ならば セッション ID と "handover.md" が破棄され、次回は完全に真っさらな新品セッションで起動される

  シナリオ: context_usage_percent は隔離ログから近似値を算出し、取得不能時は null を返す
    前提 Claude Code または Codex の隔離設定ディレクトリ内に会話ログが存在する
    もし セッション実行後にメトリクスを更新する
    ならば ログから算出された近似使用率が "sessions.<name>.context_usage_percent" に設定される
    かつ ログが欠損または解析不能な場合はエラーで落とさず "null" が設定される

  シナリオ: 実行開始時に依存する定義一式をスナップショット凍結し、実行中・中断中の編集に影響されない
    前提 "yesand run feature-pr" を実行し、承認待ち（"human_approval"）で一時停止している
    もし 一時停止中に定義ディレクトリ側の "agents/coder.yaml" の候補順序や "prompts/" を書き換える
    かつ "yesand run --resume <run-id> --approve approve" で再開する
    ならば 開始時に ".state/runs/<run-id>/definition-snapshot/" へ凍結された定義が使われ、候補番号のズレや構成破壊が起きない

  シナリオ: 完了後に --continue-from で worktree とセッションを引き継いで別ワークフローを実行できる
    前提 ワークフロー "feature-pr" が完了し、ターミナルは閉じられて worktree とセッション状態（CLI セッション ID・handover.md）がコールド保持されている
    もし "yesand run revise-pr --continue-from <run-id>" を実行する
    ならば worktree を作り直さず既存の worktree を再利用する
    かつ 同一エージェントで再開できる場合は明示的な CLI セッション ID（"--resume <id>" 等）で会話を再開する
    かつ 別エージェントへフォールバックした場合は "handover.md"（無ければブランチ差分要約）をプロンプト先頭へ自動注入して新品セッションで起動する

  シナリオ: yesand close で worktree の同一性を照合してから片付ける
    前提 実行 "<run-id>" が作成した worktree の Orca 識別子（identity 等）が状態に保存されている
    もし "yesand close <run-id>" を実行する
    ならば 保存された識別子と現在の worktree の識別子を照合し、一致した場合のみ "orca worktree rm"（"--force" なし）とセッション状態の削除を行う
    もし 同じパスに別の worktree が作り直されており識別子が一致しない
    ならば worktree の削除を拒否しエラーを報告する
