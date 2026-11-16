// パネルとワーカーの通信契約。panel.tsx と worker.ts の両方が参照する。
export {}

/** ステップの進行状態。blocked はエージェントがユーザーの回答待ちの状態。 */
export type StepStatus = 'pending' | 'running' | 'blocked' | 'done' | 'failed' | 'skipped'

export interface StepState {
  id: string
  type: 'agent' | 'command'
  /** 表示用の説明(例: `claude` / `$ npm run lint`) */
  label: string
  status: StepStatus
  /** 失敗理由や回答待ちの質問文など */
  detail?: string
  startedAt?: number
  endedAt?: number
}

export interface RunState {
  id: string
  workflow: string
  file: string
  target: string
  status: 'running' | 'blocked' | 'done' | 'failed'
  worktreeId?: string
  worktreePath?: string
  startedAt: number
  endedAt?: number
  error?: string
  steps: StepState[]
}

export interface WorkflowSummary {
  file: string
  name: string
  description?: string
  target: string
  inputs: Record<string, string>
  steps: { id: string; type: 'agent' | 'command'; label: string }[]
  /** YAML に問題がある場合のエラー(他の項目は空) */
  error?: string
}

export interface RepoChoice {
  name: string
  path: string
  /** melon: .melon/repos.yaml の事前登録 / orca: Orca の登録済み一覧 */
  source: 'melon' | 'orca'
  /** Orca に登録済みか(未登録だと実行できない) */
  inOrca: boolean
}

declare module 'orca' {
  interface PluginRequests {
    /** ワークフロー・実行先リポジトリ・実行履歴の一覧 */
    'melon.list': { output: { workflows: WorkflowSummary[]; repos: RepoChoice[]; runs: RunState[]; melonDir: string } }
    /** ワークフローを開始し、実行 ID を即座に返す(実行自体はバックグラウンド) */
    'melon.run': { input: { file: string; target?: string; inputs?: Record<string, string> }; output: { runId: string } }
  }
  interface PluginPanelEvents {
    /** 実行状態が変わるたびに全パネルへ通知する */
    'melon.run.changed': RunState
  }
}
