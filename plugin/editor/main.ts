// `*.melon.yaml` を縦のフロー図(SVG)として表示する読み取り専用ビューア。
// esbuild で dist/editor.js にバンドルされる(yaml ライブラリを同梱するため)。
import { parseWorkflow, toGraph } from '../src/workflow'

const NS = 'http://www.w3.org/2000/svg'
const W = 360, H = 64, GAP = 36

function el<K extends keyof SVGElementTagNameMap>(tag: K, attrs: Record<string, string | number>, text?: string): SVGElementTagNameMap[K] {
  const e = document.createElementNS(NS, tag)
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, String(v))
  if (text !== undefined) e.textContent = text
  return e
}

/** 長い文字列を表示幅に収める */
const clip = (s: string, n = 44) => (s.length > n ? `${s.slice(0, n - 1)}…` : s)

function render(text: string): void {
  const root = document.getElementById('root')!
  root.replaceChildren()
  const parsed = parseWorkflow(text)
  if (!parsed.ok) {
    const p = document.createElement('div')
    p.className = 'err'
    p.textContent = parsed.error
    root.append(p)
    return
  }
  const wf = parsed.workflow
  const graph = toGraph(wf)
  const height = graph.nodes.length * (H + GAP) - GAP + 8
  const svg = el('svg', { width: W + 16, height, viewBox: `0 0 ${W + 16} ${height}` })
  svg.append(el('defs', {}))
  const defs = svg.firstChild as SVGDefsElement
  const marker = el('marker', { id: 'a', markerWidth: 8, markerHeight: 8, refX: 6, refY: 4, orient: 'auto' })
  marker.append(el('path', { d: 'M0,0 L8,4 L0,8 z', class: 'arrow' }))
  defs.append(marker)

  const y = (i: number) => 4 + i * (H + GAP)
  graph.edges.forEach((_e, i) => {
    svg.append(el('path', { class: 'edge', d: `M${8 + W / 2},${y(i) + H} L${8 + W / 2},${y(i + 1)}`, 'marker-end': 'url(#a)' }))
  })
  graph.nodes.forEach((n, i) => {
    const g = el('g', {})
    g.append(el('rect', { class: `node k-${n.kind}`, x: 8, y: y(i), width: W, height: H, rx: n.kind === 'start' || n.kind === 'end' ? H / 2 : 8 }))
    const icon = n.kind === 'agent' ? '[agent] ' : n.kind === 'command' ? '[cmd] ' : ''
    g.append(el('text', { x: 8 + W / 2, y: y(i) + (n.subtitle ? 27 : 38), 'text-anchor': 'middle', 'font-weight': 600 }, clip(icon + n.title)))
    if (n.subtitle) g.append(el('text', { class: 'sub', x: 8 + W / 2, y: y(i) + 47, 'text-anchor': 'middle', 'font-size': 12 }, clip(n.subtitle)))
    svg.append(g)
  })
  root.append(svg)
}

// ファイルの内容が(外部からの書き換えを含めて)変わるたびに描き直す
orca.document!.onDidChange((doc) => {
  render(doc.content.kind === 'text' ? doc.content.text : '')
})
