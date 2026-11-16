// ワークフロー実行エンジン。Orca CLI を介して worktree 作成 → ステップ実行 → ターミナル回収を行う。
import { mkdirSync, readdirSync, readFileSync, writeFileSync, existsSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { parse } from 'yaml'
import type { OrcaCli } from './orca-cli'
import type { RepoChoice, RunState, StepState, WorkflowSummary } from './protocol'
import { interpolate, parseWorkflow, type Step, type Workflow } from './workflow'

export interface EngineContext {
  /** `.melon` ディレクトリの絶対パス */
  melonDir: string
  cli: OrcaCli
  /** ポーリング間隔(ミリ秒) */
  pollMs: number
  /** デスクトップ通知(ユーザーの注意を引く) */
  notify: (title: string, body: string) => Promise<void>
  /** 実行状態が変わったときの通知先(パネル更新用) */
  onChange: (run: RunState) => void
  log: (message: string) => void
}

const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms))
/** POSIX シェル用の単一引用符エスケープ */
const shq = (s: string) => `'${s.replace(/'/g, `'\\''`)}'`

// ---------------------------------------------------------------- 一覧系

const WORKFLOW_SUFFIX = /\.melon\.ya?ml$/

export function listWorkflows(melonDir: string): WorkflowSummary[] {
  const dir = join(melonDir, 'workflows')
  if (!existsSync(dir)) return []
  return readdirSync(dir)
    .filter((f) => WORKFLOW_SUFFIX.test(f))
    .sort()
    .map((file): WorkflowSummary => {
      const parsed = parseWorkflow(readFileSync(join(dir, file), 'utf8'))
      if (!parsed.ok) return { file, name: file, target: '', inputs: {}, steps: [], error: parsed.error }
      const wf = parsed.workflow
      return {
        file,
        name: wf.name,
        description: wf.description,
        target: wf.target,
        inputs: wf.inputs,
        steps: wf.steps.map((s) => ({
          id: s.id,
          type: s.type,
          label: s.type === 'agent' ? (s.agent ?? '') : `$ ${(s.run ?? '').split('\n')[0]}`
        }))
      }
    })
}

interface OrcaRepo {
  id: string
  path: string
  displayName: string
  kind: string
}

async function orcaRepos(cli: OrcaCli): Promise<OrcaRepo[]> {
  const res = await cli.json<{ repos: OrcaRepo[] }>(['repo', 'list'])
  return res.repos.filter((r) => r.kind === 'git')
}

/** `.melon/repos.yaml`(事前登録)の `repos: { 名前: パス }` を読む。パスは .melon からの相対も可。 */
function melonRepos(melonDir: string): { name: string; path: string }[] {
  const file = join(melonDir, 'repos.yaml')
  if (!existsSync(file)) return []
  const raw = parse(readFileSync(file, 'utf8')) as { repos?: Record<string, string | { path: string }> } | null
  return Object.entries(raw?.repos ?? {}).map(([name, v]) => ({
    name,
    path: resolve(melonDir, typeof v === 'string' ? v : v.path)
  }))
}

/** 事前登録 + Orca 登録済みの一覧を統合する。同じパスは事前登録の名前を優先。 */
export async function listRepos(ctx: Pick<EngineContext, 'melonDir' | 'cli'>): Promise<RepoChoice[]> {
  const orca = await orcaRepos(ctx.cli)
  const known = new Set(orca.map((r) => r.path))
  const out: RepoChoice[] = melonRepos(ctx.melonDir).map((r) => ({
    name: r.name,
    path: r.path,
    source: 'melon',
    inOrca: known.has(r.path)
  }))
  const used = new Set(out.map((r) => r.path))
  for (const r of orca) if (!used.has(r.path)) out.push({ name: r.displayName, path: r.path, source: 'orca', inOrca: true })
  return out
}

/** 実行先名 → Orca のリポジトリ ID。Orca 未登録のリポジトリは自動登録せずエラーにする。 */
async function resolveTarget(ctx: EngineContext, name: string): Promise<{ id: string; path: string; name: string }> {
  const orca = await orcaRepos(ctx.cli)
  const pre = melonRepos(ctx.melonDir).find((r) => r.name === name)
  if (pre) {
    const hit = orca.find((r) => r.path === pre.path)
    if (!hit) throw new Error(`"${name}"(${pre.path}) は Orca に未登録です。\`orca repo add --path ${pre.path}\` で登録してください`)
    return { id: hit.id, path: hit.path, name }
  }
  const hit = orca.find((r) => r.displayName === name || r.path === name)
  if (!hit) throw new Error(`実行先 "${name}" が repos.yaml にも Orca の登録済みリポジトリにもありません`)
  return { id: hit.id, path: hit.path, name }
}

// ---------------------------------------------------------------- 実行履歴

const runsDir = (melonDir: string) => join(melonDir, 'runs')

function saveRun(melonDir: string, run: RunState): void {
  mkdirSync(runsDir(melonDir), { recursive: true })
  writeFileSync(join(runsDir(melonDir), `${run.id}.json`), JSON.stringify(run, null, 2))
}

export function loadRuns(melonDir: string, limit = 20): RunState[] {
  const dir = runsDir(melonDir)
  if (!existsSync(dir)) return []
  return readdirSync(dir)
    .filter((f) => f.endsWith('.json'))
    .sort()
    .reverse()
    .slice(0, limit)
    .map((f) => JSON.parse(readFileSync(join(dir, f), 'utf8')) as RunState)
    // 前回のワーカー停止で中断された実行は、実行中のまま残るため失敗扱いに直す
    .map((r) => (r.status === 'running' || r.status === 'blocked' ? { ...r, status: 'failed' as const, error: r.error ?? '実行中にワーカーが停止しました' } : r))
}

// ---------------------------------------------------------------- 実行

const stamp = () => new Date().toISOString().replace(/[-:T]/g, '').slice(2, 14)

/** ワークフローを開始する。実行は非同期に進み、ここでは RunState を即座に返す。 */
export async function startRun(
  ctx: EngineContext,
  file: string,
  opts: { target?: string; inputs?: Record<string, string> }
): Promise<RunState> {
  if (!WORKFLOW_SUFFIX.test(file) || file.includes('/')) throw new Error(`不正なワークフローファイル名: ${file}`)
  const parsed = parseWorkflow(readFileSync(join(ctx.melonDir, 'workflows', file), 'utf8'))
  if (!parsed.ok) throw new Error(parsed.error)
  const wf = parsed.workflow
  const inputs = { ...wf.inputs, ...(opts.inputs ?? {}) }
  // 実行前に全プロンプト・コマンドの `${inputs.*}` を解決できるか検証する
  for (const s of wf.steps) interpolate(s.type === 'agent' ? (s.prompt ?? '') : (s.run ?? ''), inputs)

  const target = opts.target || wf.target
  const run: RunState = {
    id: `${stamp()}-${Math.random().toString(36).slice(2, 6)}`,
    workflow: wf.name,
    file,
    target,
    status: 'running',
    startedAt: Date.now(),
    steps: wf.steps.map(
      (s): StepState => ({
        id: s.id,
        type: s.type,
        label: s.type === 'agent' ? (s.agent ?? '') : `$ ${(s.run ?? '').split('\n')[0]}`,
        status: 'pending'
      })
    )
  }
  const emit = () => {
    saveRun(ctx.melonDir, run)
    ctx.onChange(structuredClone(run))
  }
  emit()
  void execute(ctx, wf, inputs, run, emit)
  return run
}

async function execute(ctx: EngineContext, wf: Workflow, inputs: Record<string, string>, run: RunState, emit: () => void) {
  try {
    const repo = await resolveTarget(ctx, run.target)
    const wt = await ctx.cli.json<{ worktree: { id: string; path: string } }>([
      'worktree', 'create', '--repo', `id:${repo.id}`, '--name', `melon-${wf.name}-${run.id.slice(0, 11)}`.replace(/[^A-Za-z0-9._-]/g, '-'), '--no-parent'
    ])
    run.worktreeId = wt.worktree.id
    run.worktreePath = wt.worktree.path
    emit()

    for (const [i, step] of wf.steps.entries()) {
      const state = run.steps[i]
      state.status = 'running'
      state.startedAt = Date.now()
      emit()
      try {
        if (step.type === 'agent') await runAgentStep(ctx, wf, step, inputs, run, state, emit)
        else await runCommandStep(ctx, step, inputs, run, state)
        state.status = 'done'
      } catch (e) {
        state.status = 'failed'
        state.detail = (e as Error).message
        throw e
      } finally {
        state.endedAt = Date.now()
        run.status = 'running'
        emit()
      }
    }
    run.status = 'done'
    await ctx.notify(`Melon: ${wf.name} 完了`, `${run.steps.length} ステップすべて成功しました`).catch((e) => ctx.log(`完了通知に失敗: ${e}`))
  } catch (e) {
    run.status = 'failed'
    run.error = (e as Error).message
    for (const s of run.steps) if (s.status === 'pending') s.status = 'skipped'
    await ctx.notify(`Melon: ${wf.name} 失敗`, run.error).catch(() => {})
  } finally {
    run.endedAt = Date.now()
    emit()
  }
}

/**
 * このステップが起動したターミナル(ptyId)だけを閉じる。
 * 起動時に返るハンドルは後で terminal_handle_stale になるため、ハンドルではなく変わらない ptyId を控え、
 * 閉じる直前に一覧から現在のハンドルを引き直す。既に閉じていれば何もしない。
 */
async function closeByPty(ctx: EngineContext, worktreeId: string, ptyId: string | undefined): Promise<void> {
  if (!ptyId) return
  try {
    const list = await ctx.cli.json<{ terminals: { handle: string; ptyId: string }[] }>(['terminal', 'list', '--worktree', `id:${worktreeId}`])
    const hit = list.terminals.find((t) => t.ptyId === ptyId)
    if (!hit) return
    await ctx.cli.json(['terminal', 'close', '--terminal', hit.handle]).catch((e) => {
      // tab_not_found は既に閉じ済みという意味なので無視する
      if (!String(e).includes('tab_not_found')) throw e
    })
  } catch (e) {
    ctx.log(`ターミナルを閉じられません (${ptyId}): ${e}`)
  }
}

/** Orca の worktree ps から、指定ペインのエージェント行を探す。 */
async function findAgent(ctx: EngineContext, worktreeId: string, paneKey: string) {
  const res = await ctx.cli.json<{ worktrees: { worktreeId: string; agents: any[] }[] }>(['worktree', 'ps', '--limit', '10000'])
  return res.worktrees.find((w) => w.worktreeId === worktreeId)?.agents.find((a) => a.paneKey === paneKey)
}

async function runAgentStep(
  ctx: EngineContext,
  wf: Workflow,
  step: Step,
  inputs: Record<string, string>,
  run: RunState,
  state: StepState,
  emit: () => void
) {
  const launchedAt = Date.now()
  // チャットではなくターミナルで起動する(状態監視と自動クローズのため)
  const launch = await ctx.cli.json<{ outcome: { handle: string; paneKey: string } }>([
    'agent', 'launch', '--agent', step.agent!, '--surface', 'terminal',
    '--worktree', `id:${run.worktreeId}`, '--prompt', interpolate(step.prompt!, inputs)
  ])
  const { handle, paneKey } = launch.outcome
  // ハンドルが古くなる前に、変わらない ptyId を控えておく
  const ptyId = await ctx.cli
    .json<{ terminal: { ptyId: string } }>(['terminal', 'show', '--terminal', handle])
    .then((r) => r.terminal.ptyId)
    .catch((e) => (ctx.log(`ptyId を取得できません: ${e}`), undefined))

  let seen = false
  let blockedNotified = false
  let doneStreak = 0
  try {
    for (;;) {
      await sleep(ctx.pollMs)
      const agent = await findAgent(ctx, run.worktreeId!, paneKey)
      if (!agent) {
        if (seen) throw new Error('エージェントのペインが途中で閉じられました')
        if (Date.now() - launchedAt > 120_000) throw new Error('エージェントの起動を確認できませんでした')
        continue
      }
      seen = true
      if (agent.interrupted) throw new Error('エージェントが中断されました')

      const needsUser = agent.state === 'waiting' || agent.state === 'blocked' || agent.programStatus?.state === 'blocked'
      if (needsUser) {
        doneStreak = 0
        if (!blockedNotified) {
          blockedNotified = true
          state.status = 'blocked'
          run.status = 'blocked'
          state.detail = agent.programStatus?.message ?? `${agent.toolName ?? '確認'}待ち`
          emit()
          // 通知 + サイドバーの未読マークで、回答待ちをユーザーに気づかせる
          await ctx.notify(`Melon: 回答待ち (${wf.name} / ${step.id})`, state.detail!).catch((e) => ctx.log(`通知失敗: ${e}`))
          await ctx.cli.json(['worktree', 'set', '--worktree', `id:${run.worktreeId}`, '--unread']).catch((e) => ctx.log(`未読化失敗: ${e}`))
        }
        continue
      }
      if (blockedNotified) {
        // ユーザーが回答して再開した
        blockedNotified = false
        state.status = 'running'
        run.status = 'running'
        state.detail = undefined
        emit()
      }
      // 起動後に done へ遷移したものだけを完了とみなす。
      // (Codex は ps に prompt を記録しないため、prompt の有無では判定できない)
      if (agent.state === 'done' && agent.stateStartedAt >= launchedAt) {
        doneStreak++
        if (doneStreak >= 2) return
      } else {
        doneStreak = 0
      }
    }
  } finally {
    // 完了・失敗を問わず、このステップのエージェントのターミナルを閉じる
    await closeByPty(ctx, run.worktreeId!, ptyId)
  }
}

async function runCommandStep(ctx: EngineContext, step: Step, inputs: Record<string, string>, run: RunState, state: StepState) {
  const dir = join(tmpdir(), 'melon', run.id)
  mkdirSync(dir, { recursive: true })
  const cmdFile = join(dir, `${step.id}.cmd.sh`)
  const statusFile = join(dir, `${step.id}.status`)
  const logFile = join(dir, `${step.id}.log`)
  const runner = join(dir, `${step.id}.run.sh`)
  writeFileSync(cmdFile, interpolate(step.run!, inputs))
  // ユーザーのコマンドは別ファイルに置き、シェルのクォートを一切経由させない。
  // 終了コードはパイプ(tee)に潰されないよう、内側のシェルでファイルへ書き出す。
  writeFileSync(
    runner,
    `sh -c 'cd "$1" && sh "$2"; echo $? > "$3"' _ ${shq(run.worktreePath!)} ${shq(cmdFile)} ${shq(statusFile)} 2>&1 | tee ${shq(logFile)}\n`
  )
  const term = await ctx.cli.json<{ terminal: { ptyId: string } }>([
    'terminal', 'create', '--worktree', `id:${run.worktreeId}`, '--title', `melon:${step.id}`, '--command', `sh ${shq(runner)}; exit`
  ])
  try {
    const deadline = Date.now() + 30 * 60_000
    while (!existsSync(statusFile)) {
      if (Date.now() > deadline) throw new Error('コマンドが 30 分以内に終了しませんでした')
      await sleep(500)
    }
    await sleep(300) // tee のログ書き込み完了待ち
    const code = Number(readFileSync(statusFile, 'utf8').trim())
    if (code !== 0) {
      const tail = existsSync(logFile) ? readFileSync(logFile, 'utf8').trim().split('\n').slice(-15).join('\n') : ''
      throw new Error(`終了コード ${code}\n${tail}`)
    }
  } finally {
    await closeByPty(ctx, run.worktreeId!, term.terminal.ptyId)
  }
}
