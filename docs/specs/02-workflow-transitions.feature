# language: ja
機能: ワークフローおよび再利用ステップの状態遷移と実行制御
  worker・command・再利用 step・入れ子 group・human_approval を組み合わせて、
  実行結果や構造化戻り値に応じた分岐と上限ステップ数による暴走防止が行えること。

  シナリオ: ステップの成功と失敗に応じて次ステップまたはワークフロー終了へ遷移する
    前提 ステップ "format" の "on_success" が "test"、"on_failure" が "finish: failure" に設定されている
    もし "format" コマンドが終了コード 0 で成功する
    ならば 次にステップ "test" が実行される
    もし "format" コマンドが終了コード 1 で失敗する
    ならば ワークフローは即座に "failure" で終了する

  シナリオ: 入れ子 group の集約結果（全て成功・一部成功・全て失敗）で分岐できる
    前提 "type: group"（"execution: parallel"）に子ステップ "vet" と "test" が含まれている
    かつ "on_all_succeeded" が "commit"、"on_some_succeeded" が "fix"、"on_all_failed" が "abort" に設定されている
    もし "vet" と "test" がともに成功する
    ならば "aggregate" は "all_succeeded" となり "commit" へ遷移する
    もし "vet" が成功し "test" が失敗する
    ならば "aggregate" は "some_succeeded" となり "fix" へ遷移する
    もし "vet" と "test" がともに失敗する
    ならば "aggregate" は "all_failed" となり "abort" へ遷移する

  シナリオ: 入れ子の group では同一階層の step または group へのみ遷移できる
    前提 "execution: sequential" の親 "group" の中に、入れ子の子 "group" と同階層のステップ "recover" が定義されている
    もし 入れ子の子 "group" の "on_all_failed" に同階層の "recover" を指定する
    ならば 起動前検証が成功し、子 "group" が全失敗したときに同階層の "recover" へ遷移する
    もし 子ステップまたは子 "group" の遷移先に親階層など別階層のステップ ID を指定する
    ならば 起動前検証が失敗する
    もし "execution: parallel" の "group" 内の子ステップまたは子 "group" に個別の遷移先を指定する
    ならば 起動前検証が失敗する

  シナリオ: ワーカーの構造化戻り値（outputs）をスキーマ検証し transitions で分岐できる
    前提 ワーカー "code-inspector" の "outputs" に boolean 型の "no_duplicate_logic" と integer 型の "matching_function_count" が定義されている
    かつ ステップ "inspect" の "transitions" が条件式で "approve"・"implement"・"finish: failure" へ分岐するよう定義されている
    もし ワーカーが "no_duplicate_logic: true" かつ "matching_function_count: 5" の "output.json" を返す
    ならば スキーマ検証を通過し "approve" へ遷移する
    もし ワーカーが必須フィールド欠落または型不一致の "output.json" を返す
    ならば スキーマ検証エラーとなりステップ "inspect" は失敗する

  シナリオ: workflows および steps 各ファイルの max_steps 超過時に強制失敗する
    前提 再利用ステップ "steps/implement-go.yaml" に "max_steps: 5" が設定されている
    かつ 差し戻しループによりファイル内の実行ステップ数が 5 を超過する
    もし ワークフローを実行する
    ならば 6 ステップ目の実行前に強制停止し、当該再利用ステップは "failure" を返す

  シナリオ: when 条件式が偽のステップは実行されずスキップ（成功扱い）となる
    前提 ステップ "approve"（"type: human_approval"）に "when: ${inputs.require_human_approval}" が設定されている
    もし "require_human_approval=false" でワークフローを実行する
    ならば "approve" は一時停止せず "status: skipped" として通過し、後続ステップへ進む

  シナリオ: human_approval で一時停止し承認または却下で再開できる
    前提 ステップ "approve"（"type: human_approval"）に到達する
    もし ワークフローを実行する
    ならば 実行は承認待ち（終了コード 3）で一時停止し、確認メッセージが表示される
    もし "--resume <run-id> --approve approve" で再開する
    ならば "approve" は成功となり後続ステップへ進む
    もし "--resume <run-id> --reject approve" で再開する
    ならば "approve" は失敗となり "on_failure" に従って遷移する
