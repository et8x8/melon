// プラグインのワーカー(Node)。パネルからの要求を受け、ワークフロー実行エンジンを動かす。
// dist/worker.mjs へ esbuild でバンドルして読み込まれる(`devbox run build`)。
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import type { OrcaWorkerApi } from 'orca/worker'
import { listRepos, listWorkflows, loadRuns, startRun, type EngineContext } from './engine'
import { OrcaCli, resolveOrcaBin } from './orca-cli'
import type { RunState } from './protocol'

/** このプラグイン(plugin/dist/worker.mjs)の親ディレクトリ直下の `.melon` を既定の設定置き場とする。 */
const DEFAULT_MELON_DIR = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..', '.melon')

/** `orca plugin open` に渡すプラグインキー。フォルダから読み込んだ開発用プラグインは `local.<id>`。 */
const PLUGIN_KEY = 'local.melon'

export default function activate(orca: OrcaWorkerApi): void {
  /** 実行中(blocked 含む)の実行。ステータスバー表示に使う。 */
  const active = new Map<string, RunState>()

  const refreshStatusBar = () => {
    const runs = [...active.values()]
    const blocked = runs.filter((r) => r.status === 'blocked').length
    void orca.host
      .call('statusBar.update', {
        id: 'melon',
        text: blocked > 0 ? `Melon: 回答待ち ${blocked}` : runs.length > 0 ? `Melon: 実行中 ${runs.length}` : 'Melon',
        tone: blocked > 0 ? 'warning' : runs.length > 0 ? 'accent' : 'neutral',
        icon: blocked > 0 ? 'bell' : 'blocks'
      })
      .catch((e) => orca.log(`ステータスバー更新失敗: ${e}`))
  }

  async function context(): Promise<EngineContext> {
    const s = await orca.settings.get()
    return {
      melonDir: typeof s.melonDir === 'string' && s.melonDir ? s.melonDir : DEFAULT_MELON_DIR,
      cli: new OrcaCli(resolveOrcaBin(typeof s.orcaBin === 'string' ? s.orcaBin : '')),
      pollMs: typeof s.pollMs === 'number' ? s.pollMs : 3000,
      notify: async (title, body) => {
        const r = await orca.host.call('notifications.show', { title, body })
        orca.log(r.delivered ? `通知を配信: ${title}` : `通知が配信されませんでした: ${title}`)
      },
      onChange: (run) => {
        if (run.status === 'running' || run.status === 'blocked') active.set(run.id, run)
        else active.delete(run.id)
        refreshStatusBar()
        orca.panels.post('melon.run.changed', run)
      },
      log: (m) => orca.log(m)
    }
  }

  orca.panels.handle('melon.list', async () => {
    const ctx = await context()
    const live = loadRuns(ctx.melonDir).map((r) => active.get(r.id) ?? r)
    return {
      workflows: listWorkflows(ctx.melonDir),
      repos: await listRepos(ctx),
      runs: live,
      melonDir: ctx.melonDir
    }
  })

  orca.panels.handle('melon.run', async (input) => {
    const run = await startRun(await context(), input.file, { target: input.target, inputs: input.inputs })
    return { runId: run.id }
  })

  // ステータスバーの押下で右サイドバーの Melon パネルを開く。
  // ワーカー API にパネルを開く呼び出しはないため、`orca plugin open` を CLI 経由で呼ぶ。
  // サイドバーが閉じていれば開き、ウィンドウの前面化やフォーカス移動はしない。
  orca.commands.register('melon.status', async () => {
    const { cli } = await context()
    await cli.json(['plugin', 'open', PLUGIN_KEY, '--panel', 'melon'])
  })
}
