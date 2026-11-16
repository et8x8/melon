// サイドバーのパネル(ビルド不要。Orca が JSX を直接読み込む)。
import {
  atom, Badge, Button, Callout, Card, Heading, Input, plugin, read, Row, Select, set, Stack, Text, update,
  type PanelContext
} from 'orca'
import type { RepoChoice, RunState, StepStatus, WorkflowSummary } from './protocol'

const workflows = atom<WorkflowSummary[]>([])
const repos = atom<RepoChoice[]>([])
const runs = atom<RunState[]>([])
const melonDir = atom('')
const loadError = atom<string | null>(null)

const DEFAULT_TARGET = '__default'
const selectedFile = atom('selectedFile', '', { persist: 'plugin' })
const targetChoice = atom('targetChoice', DEFAULT_TARGET, { persist: 'plugin' })
const inputValues = atom<Record<string, string>>({})

const TONE: Record<StepStatus | RunState['status'], 'neutral' | 'accent' | 'success' | 'warning' | 'danger'> = {
  pending: 'neutral', running: 'accent', blocked: 'warning', done: 'success', failed: 'danger', skipped: 'neutral'
}
const LABEL: Record<StepStatus | RunState['status'], string> = {
  pending: '待機', running: '実行中', blocked: '回答待ち', done: '完了', failed: '失敗', skipped: 'スキップ'
}

async function reload(): Promise<void> {
  try {
    const r = await plugin.request('melon.list')
    set(workflows, r.workflows)
    set(repos, r.repos)
    set(runs, r.runs)
    set(melonDir, r.melonDir)
    set(loadError, null)
    if (!r.workflows.some((w) => w.file === read(selectedFile))) set(selectedFile, r.workflows[0]?.file ?? '')
  } catch (e) {
    set(loadError, (e as Error).message)
  }
}

async function run(): Promise<void> {
  const file = read(selectedFile)
  const target = read(targetChoice)
  try {
    await plugin.request('melon.run', {
      file,
      target: target === DEFAULT_TARGET ? undefined : target,
      inputs: read(inputValues)
    })
    set(loadError, null)
  } catch (e) {
    set(loadError, (e as Error).message)
  }
}

export function setup(ctx: PanelContext): void {
  ctx.subscriptions.push(
    plugin.on('melon.run.changed', (changed) =>
      update(runs, (list) => [changed, ...list.filter((r) => r.id !== changed.id)])
    )
  )
  void reload()
}

function RunCard({ r }: { r: RunState }) {
  return (
    <Card title={`${r.workflow} → ${r.target}`} description={r.worktreePath ?? ''}>
      <Stack gap="xs">
        <Row justify="between">
          <Badge tone={TONE[r.status]}>{LABEL[r.status]}</Badge>
          <Text muted size="xs">{r.id}</Text>
        </Row>
        {r.steps.map((s) => (
          <Stack gap="none">
            <Row justify="between">
              <Text size="sm">{`${s.id}  (${s.label})`}</Text>
              <Badge tone={TONE[s.status]}>{LABEL[s.status]}</Badge>
            </Row>
            {s.status === 'blocked' ? (
              <Callout tone="warning" title="ユーザーの回答待ち" icon="bell">
                <Text size="xs">{s.detail ?? ''}</Text>
              </Callout>
            ) : s.status === 'failed' ? (
              <Text size="xs" tone="danger">{s.detail ?? ''}</Text>
            ) : null}
          </Stack>
        ))}
        {r.error && r.status === 'failed' ? <Text size="xs" tone="danger">{r.error}</Text> : null}
      </Stack>
    </Card>
  )
}

export default function Panel() {
  const wfs = read(workflows)
  const file = read(selectedFile)
  const wf = wfs.find((w) => w.file === file)
  const values = read(inputValues)
  const list = read(runs)
  const blocked = list.filter((r) => r.status === 'blocked').length

  return (
    <Stack gap="md">
      <Row justify="between">
        <Heading level={2}>Melon Workflows</Heading>
        <Button variant="ghost" size="xs" icon="refresh" onPress={reload}>更新</Button>
      </Row>
      {read(loadError) ? <Callout tone="danger" title="エラー"><Text size="xs">{read(loadError) ?? ''}</Text></Callout> : null}
      {blocked > 0 ? (
        <Callout tone="warning" title={`${blocked} 件が回答待ちです`} icon="bell">
          <Text size="xs">該当ワークフローの worktree のターミナルタブで回答してください。</Text>
        </Callout>
      ) : null}

      <Select
        label="ワークフロー"
        value={file}
        options={wfs.map((w) => ({ value: w.file, label: w.error ? `${w.file} (エラー)` : w.name }))}
        onChange={(v) => set(selectedFile, v)}
      />
      {wf?.error ? <Text size="xs" tone="danger">{wf.error}</Text> : null}
      {wf && !wf.error ? (
        <Stack gap="sm">
          <Text size="xs" muted>{wf.description ?? ''}</Text>
          <Select
            label="実行先リポジトリ"
            value={read(targetChoice)}
            options={[
              { value: DEFAULT_TARGET, label: `ワークフロー既定 (${wf.target})` },
              ...read(repos).map((r) => ({
                value: r.name,
                label: `${r.name}${r.source === 'melon' ? ' [repos.yaml]' : ''}${r.inOrca ? '' : ' (Orca未登録)'}`,
                disabled: !r.inOrca
              }))
            ]}
            onChange={(v) => set(targetChoice, v)}
          />
          {Object.keys(wf.inputs).map((key) => (
            <Input
              label={`入力: ${key}`}
              value={values[key] ?? wf.inputs[key]}
              onChange={(v) => update(inputValues, (m) => ({ ...m, [key]: v }))}
            />
          ))}
          <Text size="xs" muted>{wf.steps.map((s) => `${s.id}(${s.label})`).join(' → ')}</Text>
          <Button icon="play" onPress={run}>実行 (新しい worktree を作成)</Button>
        </Stack>
      ) : null}

      <Heading level={3}>実行履歴</Heading>
      {list.length === 0 ? <Text size="xs" muted>まだ実行されていません</Text> : list.map((r) => <RunCard r={r} />)}
      <Text size="xs" muted>{`設定: ${read(melonDir)}`}</Text>
    </Stack>
  )
}
