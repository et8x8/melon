# 05. 実装計画・検証仕様・受け入れ基準

## 1. 実装フェーズ計画（Roadmap）

実装担当 AI エージェントは、以下の 4 フェーズの順序で実装と検証を進めます。各フェーズ完了ごとにテストを実行し、グリーンであることを確認してから次フェーズへ進みます。

### Phase 1: 基盤・状態ストア・プラグイン骨格
- `orca plugin create` 相当のディレクトリ構成を作成し、`orca-plugin.json`、`tsconfig.json`、`package.json` を整備する。
- `.org/state.db` のマイグレーション・`StateWriter`（トランザクション管理 + `.org/org-state.md` / `.org/org-state.json` 自動再生成フック）を実装する。
- `orca plugin validate` および `orca plugin types` がエラーゼロで通る状態にする。

### Phase 2: Hook ガード・イベント同期
- `src/guard.ts`（`agent.tool.before`, `agent.prompt.before`, `workspace.create.before`, `terminal.send` 用の純粋関数評価エンジン）を実装する。
- `src/worker.ts` に Hook・Event ハンドラと `orca.panels.handle` RPC を接続する。
- `guard.ts` に対する網羅的なユニットテスト（許可ケース・拒否ケース・境界ケース）を作成する。

### Phase 3: コックピット UI パネル & ステータスバー
- `src/panel.tsx`（`ui: "components"`）およびチェック用フィクスチャ `src/panel.check.ts` を実装する。
- `statusBar.update` による稼働ワーカー数・承認待ちバッジのリアルタイム更新を実装する。
- `orca plugin check` と `orca plugin shot` による描画確認を行う。

### Phase 4: スキル群 & テンプレート整備
- Secretary 用の薄い `CLAUDE.md`（および `AGENTS.md`）テンプレートを作成する。
- `.claude/skills/org-*/SKILL.md`（`org-start`, `org-delegate`, `org-escalation`, `org-pull-request`, `org-retro`, `org-curate`, `org-suspend`, `org-resume`）を作成する。
- `.org/registry/projects.example.md` および `.org/knowledge/` 初期ディレクトリを作成する。

---

## 2. 実装時のターゲットディレクトリ構成

実装完了時のリポジトリ構成は以下の通りです。

```text
.
├── docs/                                # 本設計書・仕様書群
├── plugin/                              # Orca プラグイン本体 (agent-org)
│   ├── orca-plugin.json                 # マニフェスト (v2, trusted-worker)
│   ├── package.json
│   ├── tsconfig.json                    # ./.orca/types/tsconfig.json を継承
│   ├── src/
│   │   ├── worker.ts                    # activate(orca): Hooks, Events, RPC
│   │   ├── guard.ts                     # ロール別ツール/コマンド遮断ロジック (純粋関数)
│   │   ├── state_writer.ts              # SQLite SoT 操作 & Markdown/JSON スナップショット生成
│   │   ├── knowledge.ts                 # knowledge/raw 件数カウント & 閾値判定
│   │   ├── types.ts                     # 共有型定義 (CockpitStateSnapshot 等)
│   │   ├── panel.tsx                    # サイドバーコックピット UI (ui: "components")
│   │   └── panel.check.ts               # UI 状態別レンダリング検証フィクスチャ
│   └── tests/
│       ├── guard.test.ts                # ガードルール単体テスト
│       ├── state_writer.test.ts         # 状態遷移・不変条件・スナップショットテスト
│       └── worker.test.ts               # Hook/Event ハンドラ結合テスト
├── skills/                              # Orca / Claude スキル群
│   ├── org-start/SKILL.md
│   ├── org-delegate/SKILL.md
│   ├── org-escalation/SKILL.md
│   ├── org-pull-request/SKILL.md
│   ├── org-retro/SKILL.md
│   ├── org-curate/SKILL.md
│   ├── org-suspend/SKILL.md
│   └── org-resume/SKILL.md
└── templates/                           # 導入プロジェクト向けテンプレート
    ├── CLAUDE.md                        # Secretary 行動指針（薄く保つ）
    ├── .gitignore.org                   # .org/state.db, .org/knowledge/raw/ 等の除外設定
    └── registry/
        └── projects.example.md          # プロジェクト登録テンプレート
```

---

## 3. 検証・テスト計画

実装エージェントは、以下のコマンドをすべて実行してパスすることを確認します。

### 3.1 静的検証・型チェック
```bash
orca plugin types ./plugin --json
npx tsc -p ./plugin
orca plugin validate ./plugin --json
```

### 3.2 単体テスト・結合テスト
```bash
# Node テストランナー (または Vitest) によるロジック・状態遷移テスト
npm test --prefix ./plugin
```
**必須テスト項目**:
1. **状態遷移不変条件**: 閉じた 7 値以外の `runs.status` 書き込みが拒否されること。
2. **予約枠チェック**: `queued`, `in_use`, `review` の合計が `maxConcurrentWorkers` に達した際、新規作成がブロックされること。
3. **Fail-Closed ガード**:
   - Worker による `git push`, `git push --force`, `git reset --hard`, `--no-verify`, `.env` 読み書き、他ワーカー worktree への書き込みがすべて `{ deny: ... }` を返すこと。
   - Reviewer による一切のファイル書き込みが `{ deny: ... }` を返すこと。
   - Curator による `.org/knowledge/` 以外へのファイル書き込みが `{ deny: ... }` を返すこと。

### 3.3 Orca プラグイン実機シミュレーション検証
```bash
# パネル描画・ワーカー起動チェック
orca plugin check ./plugin --json

# 開発ロード時の Hook / Event シミュレーション
orca plugin dev emit ./plugin agent.status.changed --data '{"workspaceId":"ws-1","paneKey":"p-1","state":"done","receivedAt":1700000000}' --json
orca plugin dev hook ./plugin agent.tool.before --data '{"tool":"bash","command":"git push --force"}' --json
orca plugin dev request ./plugin getState --data '{}' --json
```

---

## 4. 受け入れ基準（Acceptance Criteria）

人間の最終レビュー時に、以下の項目がすべて満たされていることをもって実装完了とします。

- [ ] `orca plugin validate ./plugin --json` が終了コード `0` でパスすること。
- [ ] `orca plugin check ./plugin --json` でパネルおよびワーカーエラーが発生しないこと。
- [ ] すべての単体テスト（`guard.test.ts`, `state_writer.test.ts`, `worker.test.ts`）がパスすること。
- [ ] `agent.tool.before` フックで Worker の危険操作（`git push --force`, `rm -rf`, スコープ外編集）が確実に `{ deny }` で遮断されることがテストで証明されていること。
- [ ] Secretary → Worker 派遣 → `ask` エスカレーション → `worker_done` → Reviewer 独立レビュー → 人間承認ゲートの一連のフローが、`orca orchestration` コマンドベースで動作手順としてスキルに記述されていること。
- [ ] `.org/state.db` の更新に伴い `.org/org-state.md` が自動再生成され、`/org-suspend` → `/org-resume` で状態が欠落なく復元できること。
