// ワークフロー YAML の型・パース・検証・グラフ化。
// ワーカー(Node)とカスタムエディタ(ブラウザ)の両方から使うため、Node 固有 API には依存しない。
import { parse } from 'yaml'

export type StepType = 'agent' | 'command'

export interface Step {
  id: string
  type: StepType
  /** type=agent: 起動するエージェント(claude / codex など) */
  agent?: string
  /** type=agent: エージェントへ渡すプロンプト */
  prompt?: string
  /** type=command: 実行するシェルコマンド */
  run?: string
}

export interface Workflow {
  name: string
  description?: string
  /** 実行先リポジトリ名(repos.yaml の名前、または Orca 登録済みリポジトリの表示名) */
  target: string
  /** `${inputs.キー}` に埋め込む入力の既定値 */
  inputs: Record<string, string>
  steps: Step[]
}

export type ParseResult = { ok: true; workflow: Workflow } | { ok: false; error: string }

/** YAML テキストをワークフローとして読み込み、構造を検証する。 */
export function parseWorkflow(text: string): ParseResult {
  let raw: unknown
  try {
    raw = parse(text)
  } catch (e) {
    return { ok: false, error: `YAML の構文エラー: ${(e as Error).message}` }
  }
  if (!raw || typeof raw !== 'object') return { ok: false, error: 'ルートはマップである必要があります' }
  const r = raw as Record<string, unknown>
  if (typeof r.name !== 'string' || !r.name) return { ok: false, error: '`name` が必要です' }
  if (typeof r.target !== 'string' || !r.target) return { ok: false, error: '`target`(実行先リポジトリ名)が必要です' }
  if (!Array.isArray(r.steps) || r.steps.length === 0) return { ok: false, error: '`steps` が空です' }

  const steps: Step[] = []
  const seen = new Set<string>()
  for (const [i, s] of (r.steps as unknown[]).entries()) {
    const at = `steps[${i}]`
    if (!s || typeof s !== 'object') return { ok: false, error: `${at} はマップである必要があります` }
    const o = s as Record<string, unknown>
    if (typeof o.id !== 'string' || !/^[a-z0-9][a-z0-9_-]*$/i.test(o.id)) {
      return { ok: false, error: `${at}.id は英数字・_・- のみで指定してください` }
    }
    if (seen.has(o.id)) return { ok: false, error: `${at}.id "${o.id}" が重複しています` }
    seen.add(o.id)
    if (o.type === 'agent') {
      if (typeof o.agent !== 'string' || typeof o.prompt !== 'string') {
        return { ok: false, error: `${at}(agent)には \`agent\` と \`prompt\` が必要です` }
      }
      steps.push({ id: o.id, type: 'agent', agent: o.agent, prompt: o.prompt })
    } else if (o.type === 'command') {
      if (typeof o.run !== 'string') return { ok: false, error: `${at}(command)には \`run\` が必要です` }
      steps.push({ id: o.id, type: 'command', run: o.run })
    } else {
      return { ok: false, error: `${at}.type は agent か command を指定してください` }
    }
  }

  const inputs: Record<string, string> = {}
  if (r.inputs && typeof r.inputs === 'object') {
    for (const [k, v] of Object.entries(r.inputs as Record<string, unknown>)) inputs[k] = String(v)
  }
  return {
    ok: true,
    workflow: {
      name: r.name,
      description: typeof r.description === 'string' ? r.description : undefined,
      target: r.target,
      inputs,
      steps
    }
  }
}

/** `${inputs.キー}` を値で置換する。未定義のキーはエラーにする。 */
export function interpolate(template: string, inputs: Record<string, string>): string {
  return template.replace(/\$\{inputs\.([A-Za-z0-9_-]+)\}/g, (_m, key: string) => {
    if (!(key in inputs)) throw new Error(`入力 "${key}" が未定義です`)
    return inputs[key]
  })
}

/** 可視化用のグラフ。開始ノード → 各ステップ → 終了ノードの直列。 */
export interface GraphNode {
  id: string
  kind: 'start' | 'agent' | 'command' | 'end'
  title: string
  subtitle: string
}
export interface Graph {
  nodes: GraphNode[]
  edges: { from: string; to: string }[]
}

export function toGraph(wf: Workflow): Graph {
  const nodes: GraphNode[] = [{ id: '__start', kind: 'start', title: wf.name, subtitle: `実行先: ${wf.target}` }]
  for (const s of wf.steps) {
    nodes.push({
      id: s.id,
      kind: s.type,
      title: s.id,
      subtitle: s.type === 'agent' ? `agent: ${s.agent}` : `$ ${(s.run ?? '').split('\n')[0]}`
    })
  }
  nodes.push({ id: '__end', kind: 'end', title: '完了', subtitle: '' })
  const edges = nodes.slice(1).map((n, i) => ({ from: nodes[i].id, to: n.id }))
  return { nodes, edges }
}
