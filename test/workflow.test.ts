// ワークフロー YAML のパース・検証・補間のテスト(`orca plugin test` で実行)
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { interpolate, parseWorkflow, toGraph } from '../plugin/src/workflow.ts'

const VALID = `
name: wf
target: melon
inputs: { task: hello }
steps:
  - { id: a, type: agent, agent: claude, prompt: "do \${inputs.task}" }
  - { id: b, type: command, run: "echo ok" }
`

test('正しい YAML を読み込める', () => {
  const r = parseWorkflow(VALID)
  assert.ok(r.ok)
  assert.equal(r.workflow.steps.length, 2)
  assert.equal(r.workflow.inputs.task, 'hello')
})

test('グラフは 開始 → 各ステップ → 終了 の直列になる', () => {
  const r = parseWorkflow(VALID)
  assert.ok(r.ok)
  const g = toGraph(r.workflow)
  assert.deepEqual(g.nodes.map((n) => n.id), ['__start', 'a', 'b', '__end'])
  assert.equal(g.edges.length, 3)
})

test('ステップ ID の重複・種別の誤り・target 欠落を拒否する', () => {
  assert.equal(parseWorkflow(VALID.replace('id: b', 'id: a')).ok, false)
  assert.equal(parseWorkflow(VALID.replace('type: command', 'type: nope')).ok, false)
  assert.equal(parseWorkflow(VALID.replace('target: melon', '')).ok, false)
})

test('入力の補間と未定義キーのエラー', () => {
  assert.equal(interpolate('x ${inputs.task}', { task: 'y' }), 'x y')
  assert.throws(() => interpolate('${inputs.missing}', {}))
})
