# language: ja
機能: OS サンドボックス隔離・Orca ソケット通信・多層防御
  nono によるカーネル隔離、Orca 標準のソケット通信（orchestration）、差分パス検査、
  サンドボックス内コマンド実行により、仕様変更耐性と安全性を両立できること。

  シナリオ: ワーカーは Orca 標準の orchestration ソケット通信で完了報告・質問・追加指示の授受を行う
    前提 ワーカーは nono サンドボックス内で起動され、Orca のローカルソケットおよび設定ファイルへのアクセスが許可されている
    もし ワーカーが作業を完了し、"orca orchestration send --type worker_done" で完了報告を送る
    ならば ランタイムは Orca の完了通知を受けてステップ完了として扱う（必要に応じ "output.json" をリンク非追従で検証する）
    もし ワーカーが "orca orchestration ask" で質問を送る
    ならば ランタイムはユーザーへ質問を提示し、"orca orchestration reply" で回答をワーカーへ返す
    もし 同一セッションへ 2 回目以降の追加指示を送る
    ならば "orca terminal send" は使わず、新しいターミナルで CLI の会話再開（"--resume <ID>" 等）を起動して "orca orchestration worker-start --terminal" でタスクを渡し、完了後にターミナルを閉じる

  シナリオ: 権限不足時は Orca 経由でエスカレーションし、承認後に同一 worktree で再起動する
    前提 ワーカーが許可外のパスまたはドメインへのアクセスを必要とし、"orca orchestration send --type escalation" で要求内容と理由を通知する
    もし ランタイムがエスカレーション通知を検知する
    ならば 実行は承認待ち（終了コード 3）で一時停止し、要求されたパス・通信先と理由をそのまま表示する
    もし ユーザーが "--resume <run-id> --approve escalation" で承認する
    ならば ランタイムは作業中の worktree を維持したまま、承認されたパス・通信先を nono 設定へ追加してワーカーを再起動する

  シナリオ: allowed_diff_paths の範囲外を変更したワーカーの完了を拒否する
    前提 ワーカー "go-programmer" の "allowed_diff_paths" が ["**/*.go", "go.mod", "go.sum"] に設定されている
    もし ワーカーが "README.md" または ".git/config" を変更して完了報告を送る
    ならば ランタイムは許可範囲外の変更または ".git" の改ざんを検出し、当該ステップを失敗とする

  シナリオ: PATH ラッパーは誤操作を防止し、push の実効防御は通信制限と認証非渡しで担保される
    前提 ワーカーの "command_policy.deny_commands" に "git push" が設定され、push 用認証情報はサンドボックスへ渡されていない
    もし ワーカーが "git push" を実行する
    ならば PATH ラッパーおよび Git 設定によりコマンドがブロックされる
    かつ 仮に環境変数を変更してラッパーを回避しても、nono の通信先許可リストと認証非渡しによりリモートへの push は成立しない

  シナリオ: ワーカーが書いたコードを実行する command ステップはサンドボックス内で実行される
    前提 "type: command" ステップに "sandbox" が設定されている
    もし "go test ./..." を実行する
    ならば nono サンドボックス内で、秘密情報を含まない最小限の環境変数のみを使って実行される
    かつ "env" に "NONO_" で始まる環境変数名が指定されている場合は起動前検証および実行時に拒否される

  シナリオ: import-commit は検証済みツリーと一致しないコミットおよび Git LFS 等のフィルター対象を拒否する
    前提 検証候補のツリー署名が保存されている
    もし コミット内容と検証候補の内容・実行ビットが一致し、worktree も検証候補のままである
    ならば 元のリポジトリへコミットが取り込まれる
    もし コミット対象に Git LFS などのフィルターで変換されるファイルが含まれる
    ならば 内容のバイト照合ができないため取り込みを拒否して失敗とする

  シナリオ: Linux 環境では Orca ソケットを個別許可し、鍵ファイルへのアクセスを遮断する
    前提 "config.yaml" に "orca.runtime_file" と OS 別マップ形式の "orca.sandbox_read_paths" が設定されている
    もし ランタイムが nono サンドボックス内でワーカーを起動する
    ならば "orca-runtime.json" から unix ソケットの endpoint を解決して "--allow-unix-socket" で個別許可し、"--allow-cwd" を付与して起動する
    かつ ワーカーは Orca の orchestration 通信を実行でき、Orca ユーザーデータディレクトリ内の鍵ファイルは読み取れない

  シナリオ: config.yaml で nono.enabled が false の場合は警告を出して nono なしで起動し、ソフトガードと事後検査を維持する
    前提 "config.yaml" に "nono.enabled: false" が設定されている
    もし ワークフローを実行する
    ならば 開始時にパス・通信制限が効かない旨の警告を 1 回出力する
    かつ ワーカーは env -i と PATH ラッパー付きで nono なし起動され、サンドボックス付き command も最小環境変数・TMPDIR・実行後 ".git" 改ざん検査を維持する
    かつ "secrets_proxy: true" のワーカーは警告のみ出力して起動する（認証情報の代替注入は行わない）
    かつ すべてのワーカーを書き込み可能扱いとし、並列 group への複数ワーカー配置は検証および実行時に拒否する
