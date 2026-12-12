# melon

melon は、Orca と各種 CLI エージェントを Docker Compose で動かす環境です。本体（`compose.yaml`）に加えて、利用者が必要なサービスだけを選んで追加できるアドオンを持ちます。

## 用語

### アドオン

**アドオン**:
`addons/` 以下に置かれた、利用者が有効/無効を切り替える単位の Compose ファイル。1 つのアドオンが、その機能に必要な複数のサービスを含むことがある。利用者が `compose.override.yaml` の `include` に書いたものだけがプロジェクトに加わる。
_Avoid_: 拡張、プラグイン、追加サービス

**本体**:
`compose.yaml` に定義された `app-init`・`app`・`dind` の 3 サービス。アドオンを 1 つも取り込まなくても単独で動く。
_Avoid_: ベース、コア

### rclone

**ストレージ**:
リポジトリ直下の `storage/`。rclone のマウント用サービスがクラウド上の暗号化領域をマウントする先で、`app` と `gitea` から `/mnt/storage` として見える。
_Avoid_: 共有ディレクトリ、データディレクトリ

**cloud リモート**:
利用者が rclone config で作る、実際のクラウドストレージを指す rclone のリモート。名前は利用者が自由に付けてよい。
_Avoid_: バックエンド

**crypt リモート**:
cloud リモートの上にかぶせる、rclone の暗号化リモート。アドオンはこの名前（`crypt`）を前提とする。
_Avoid_: 暗号化ストレージ

**rclone 設定ボリューム**:
cloud リモートと crypt リモートの設定を保持する名前付きボリューム `rclone_config`。rclone を使う全サービスが共有する。
_Avoid_: rclone.conf

## 関係

- アドオンは `tailscale`・`gitea`・`rclone` の 3 つ。各アドオンは単独で取り込んでも起動できる。
- `gitea` アドオンは、Gitea 本体に加えて、Gitea 用のストレージのマウントとバックアップを常に含む。Gitea を使う利用者は、rclone 設定ボリュームの設定も必要になる。
- `rclone` アドオンは、`app` 用のストレージのマウントと `home` のバックアップを含む。
- `app` にストレージを見せるマウント行は、アドオンではなく `compose.override.yaml` 側に書く。`include` で取り込んだファイルから既存サービスを書き換えることは、Compose の仕様で保証されていないため。
- バックアップ用のサービスは profile `backup` に属し、明示したときだけ動く。2 つのバックアップは crypt リモート上の別々のパスへ同期する。

## 設計上の決定

- アドオンの取り込み方式は、`compose.override.yaml` の `include` にする。`COMPOSE_FILE` や `-f` は使わない。
- アドオンは、利用者が有効/無効を切り替える単位で区切る。1 サービス 1 ファイルにはしない。単体で有効にしても意味をなさないサービス（例：Gitea 用のバックアップだけ）を、利用者が選べないようにするため。
- アドオンのディレクトリは、アドオンごとに分ける（`addons/tailscale/`、`addons/gitea/`、`addons/rclone/`）。
- rclone の設定（cloud リモート・crypt リモートとも）は、rclone 設定ボリュームの中で対話的に行う。環境変数やホストの `rclone.conf` は使わない。そのため、crypt リモートのパスワードはボリュームの中にしか残らない。ボリュームを削除する前に、利用者が自分で控えておく必要がある。
