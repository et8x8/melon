# 01. 全体アーキテクチャ設計書

## 1. 4層アーキテクチャ

本システムは、責務を明確に分離した **4層スタック** として構成します。

```mermaid
flowchart TB
    User["人間 (Operator)"]

    subgraph L4["Layer 4: エージェント・スキル層 (AI Agents & Skills)"]
        Sec["Secretary (Coordinator)<br/>対話・タスク分解・判断・報告"]
        Worker["Worker (Task Executor)<br/>実装・調査・テスト"]
        Rev["Reviewer (Independent)<br/>別モデルによる独立レビュー"]
        Cur["Curator (On-demand)<br/>知見整理・スキル改善提案"]
    end

    subgraph L3["Layer 3: 状態・ナレッジ永続層 (State & Knowledge)"]
        DB[(".org/state.db (SQLite)<br/>Run / Session / Event 正本")]
        Snap[".org/org-state.md<br/>人間可読スナップショット (派生)"]
        Know[".org/knowledge/<br/>raw/ (一時) & curated/ (Git管理)"]
        Reg[".org/registry/<br/>projects.md & org-config.json"]
    end

    subgraph L2["Layer 2: Orca プラグイン層 (agent-org Plugin)"]
        PW["Plugin Worker (Node)<br/>Hooks / Events / StateWriter"]
        UI["Cockpit Panel (TSX Components)<br/>進捗・承認ゲート・操作UI"]
        SB["StatusBar Item<br/>稼働ワーカー数・承認待ち表示"]
    end

    subgraph L1["Layer 1: Orca ランタイム基盤 (Orca Native)"]
        Orch["orca orchestration<br/>Run / Task DAG / Send / Ask / Gate"]
        WT["orca worktree & agent<br/>隔離ワークツリー & エージェント起動"]
        HookHost["Orca Hook / Event Host<br/>agent.tool.before 等"]
    end

    User <-->|"対話 / 承認"| Sec
    User <-->|"状態確認 / ワンクリック承認"| UI
    Sec -->|"orca orchestration"| Orch
    Orch -->|"起動・メッセージ"| Worker
    Orch -->|"起動・メッセージ"| Rev
    Orch -->|"閾値超過時のみ起動"| Cur
    HookHost <-->|"同期ガード / 非同期通知"| PW
    PW <-->|"R/W"| DB
    PW -->|"生成"| Snap
    PW <-->|"RPC"| UI
    PW -->|"更新"| SB
    Worker -->|"学び記録"| Know
    Cur -->|"整理"| Know
    Sec -->|"名前解決"| Reg
    L1 --- WT
```

---

## 2. 各層の責務詳細

### Layer 1: Orca ランタイム基盤（標準機能）
- **`orca orchestration`**: Run（目的単位の名前空間）、Task DAG（依存関係付きタスク）、Worker Dispatch、双方向メッセージング（`send` / `ask` / `reply`）、Decision Gate（`gate-create` / `gate-resolve`）を提供。
- **リアクティブ起床**: Coordinator（Secretary）はポーリングループを回す必要がなく、ワーカーの `ask` や `worker_done` 到着時に Orca によって自動的にターンが再開される。
- **Worktree 隔離**: `--worktree new-child` または `--worktree new-top-level` により、タスクごとの独立した Git worktree を作成する。

### Layer 2: Orca プラグイン層 (`agent-org`)
- **`trusted-worker` プロファイル**: バックグラウンドの Node.js ワーカーとして常駐し、以下の責務を持つ。
  1. **Hook による強制ガード**: `agent.tool.before`, `agent.prompt.before`, `agent.launch.before`, `workspace.create.before`, `terminal.send` をフックし、権限逸脱や危険コマンドを Orca レベルで遮断する（`onError: "deny"` の fail-closed 設計）。
  2. **イベント駆動の状態同期**: `agent.status.changed`, `workspace.created`, `workspace.removed` を購読し、SQLite (`.org/state.db`) へ状態を記録・スナップショット再生成を行う。
  3. **コックピット UI の提供**: サイドバーパネル（`ui: "components"`）とステータスバーを通じて、現在の Run、ワーカー稼働状況、人間の判断待ちゲート（Decision Gate / PR 承認）を一覧表示・操作可能にする。

### Layer 3: 状態・ナレッジ永続層
- **`.org/state.db` (SQLite)**: 組織セッション・Run・ワークスペース台帳・監査イベントの唯一の正本（Single Source of Truth）。
- **`.org/org-state.md` / `.org/org-state.json`**: `state.db` のコミット後に自動再生成される派生ビュー（人間および AI の `/org-resume` 時参照用）。直接編集は禁止。
- **`.org/knowledge/`**: ワーカーが記録した生の知見（`raw/`）と、Curator が整理・統合した知見（`curated/`）。

### Layer 4: エージェント・スキル層
- **CLAUDE.md / エージェント指示は薄く保つ**: 基本原則と境界のみを記述し、詳細手順はスキル（`.claude/skills/org-*/SKILL.md`）に分離する（プログレッシブ・ディスクロージャー）。

---

## 3. 主要ワークフローのシーケンス図

### 3.1 タスク委譲〜完了〜独立レビュー〜PR作成フロー

```mermaid
sequenceDiagram
    autonumber
    actor User as 人間
    participant Sec as Secretary (Coordinator)
    participant Plugin as agent-org Plugin (Hooks/DB)
    participant Orca as Orca Orchestration
    participant W as Worker (Claude等)
    participant R as Reviewer (Codex等)

    User->>Sec: 作業依頼（「〇〇機能を実装して」）
    Sec->>Sec: 2レーン判定（重量レーンを選択）
    Sec->>Sec: タスク分解 & Run/Task 作成 (queued)
    Sec->>Orca: orca orchestration worker-start --worktree new-child --agent claude
    Orca->>Plugin: Hook: workspace.create.before / agent.launch.before
    Plugin-->>Orca: 許可 & state.db 更新 (queued → in_use)
    Orca->>W: タスク指示（brief）を注入して起動
    Note over Sec: Secretary はターンを終了し待機（ロックされない）

    W->>W: ブランチ作業・実装・テスト実行
    W->>Plugin: Hook: agent.tool.before (毎回検査)
    Plugin-->>W: スコープ内なら許可 / push等は deny

    opt 判断が必要な場合 (Escalation)
        W->>Orca: orca orchestration ask --question "..."
        Orca->>Sec: 質問通知で Secretary を起床
        Sec->>User: 判断を仰ぐ（選択肢提示）
        User-->>Sec: 判断回答
        Sec->>Orca: orca orchestration reply --id <msg_id>
        Orca->>W: 回答を届けて Worker を再開
    end

    W->>W: knowledge/raw/ に技術的学びを記録
    W->>Orca: worker_done（完了報告 + 証跡）
    Orca->>Sec: 完了通知で Secretary を起床

    Sec->>Orca: worker-start --agent codex (独立レビュー)
    Orca->>R: 差分・設計のレビュー実行
    R-->>Orca: レビュー結果 (Blocker/Major 有無)
    Orca->>Sec: レビュー完了通知

    alt Blocker/Major あり
        Sec->>Orca: send --to dispatch:<W> (修正指示)
        Orca->>W: 修正ループ
    else Blocker/Major なし
        Sec->>Plugin: state.db 更新 (in_use → review)
        Sec->>User: 成果報告 & PR作成・Push 承認要求（人間ゲート）
        User-->>Sec: 承認（「PR作って」）
        Sec->>Orca: PR作成・CI監視・マージ処理
        Sec->>Plugin: state.db 更新 (review → completed)
    end
```

### 3.2 知見整理・自己成長ループ（Curator フロー）

```mermaid
sequenceDiagram
    autonumber
    participant W as Worker
    participant FS as .org/knowledge/
    participant Plugin as agent-org Plugin
    participant Sec as Secretary
    participant Cur as Curator (On-demand)
    actor User as 人間

    W->>FS: raw/YYYY-MM-DD-{topic}.md を追記
    W->>Sec: worker_done
    Sec->>Plugin: クローズ処理時に raw/ 件数をチェック
    alt raw/ ファイル数 < 閾値 (既定: 5件)
        Plugin-->>Sec: スキップ（起動不要）
    else raw/ ファイル数 >= 閾値
        Plugin-->>Sec: キュレーション推奨通知
        Sec->>Cur: orca orchestration worker-start --spec "/org-curate"
        Cur->>FS: raw/ を読み込み、重複統合・構造化して curated/ へ移動
        Cur->>Cur: 同種パターン >= 3件 ならスキル/ルール改善案を作成
        Cur-->>Sec: 整理完了 & 改善提案を報告
        Sec->>User: スキル/ルール更新の承認依頼
        User-->>Sec: 承認
        Sec->>FS: スキル・CLAUDE.md を更新
    end
```

---

## 4. `claude-org-ja` からの主要な設計変更点

1. **Dispatcher ロールの廃止**:
   - `claude-org-ja` ではペイン起動・プロンプト承認の待ち時間を Secretary から切り離すため Dispatcher が常駐していた。
   - Orca では `orca orchestration worker-start` がワークツリー作成とエージェント起動を構造化 API として提供し、さらに Plugin Worker がイベント・状態記録を非同期で代行するため、Dispatcher インスタンスを削減し、トークン消費と通信ホップを削減する。
2. **UI コックピットの統合**:
   - Python 製 HTTP/SSE サーバー（`dashboard/server.py`）や tmux コックピットの代わりに、Orca プラグインの `components` パネルでネイティブ UI を提供する。
3. **複数プロバイダ（Claude / Codex 等）の協調**:
   - Orca は複数エージェント CLI を統一インターフェースで起動できるため、実装と独立レビューで異なるモデル・エージェントを自然に組み合わせる。
