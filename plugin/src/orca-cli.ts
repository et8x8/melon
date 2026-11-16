// Orca CLI(`orca ... --json`)の薄いラッパー。引数は配列のまま渡し、シェルを経由しない。
import { execFile } from 'node:child_process'
import { existsSync } from 'node:fs'

const MAC_APP_BIN = '/Applications/Orca.app/Contents/Resources/bin/orca'

/** 使う orca 実行ファイルを決める。設定 > PATH 上の orca > macOS アプリ同梱、の順。 */
export function resolveOrcaBin(setting: string): string {
  if (setting) return setting
  for (const dir of (process.env.PATH ?? '').split(':')) {
    if (dir && existsSync(`${dir}/orca`)) return `${dir}/orca`
  }
  return MAC_APP_BIN
}

export class OrcaCli {
  constructor(private readonly bin: string) {}

  /** `orca <args> --json` を実行して result を返す。ok=false は例外にする。 */
  async json<T = any>(args: string[], timeoutMs = 120_000): Promise<T> {
    const stdout = await new Promise<string>((resolve, reject) => {
      execFile(this.bin, [...args, '--json'], { maxBuffer: 64 * 1024 * 1024, timeout: timeoutMs }, (err, out, errOut) => {
        // 失敗時も JSON が stdout に出るため、まず中身を見てから判断する
        if (err && !out) reject(new Error(`orca ${args.slice(0, 2).join(' ')} 失敗: ${errOut || err.message}`))
        else resolve(out)
      })
    })
    const parsed = JSON.parse(stdout)
    if (!parsed.ok) throw new Error(`orca ${args.slice(0, 2).join(' ')}: ${parsed.error?.message ?? 'unknown error'}`)
    return parsed.result as T
  }
}
