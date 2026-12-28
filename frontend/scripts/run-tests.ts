import { spawnSync } from 'node:child_process'
import { readdir } from 'node:fs/promises'
import { join, relative } from 'node:path'

const ROOTS = ['features', 'lib']

async function collectTests(dir: string, out: string[]): Promise<void> {
  let entries
  try {
    entries = await readdir(dir, { withFileTypes: true })
  } catch {
    return
  }
  for (const entry of entries) {
    const full = join(dir, entry.name)
    if (entry.isDirectory()) {
      await collectTests(full, out)
    } else if (entry.isFile() && entry.name.endsWith('.test.ts')) {
      out.push(full)
    }
  }
}

async function main(): Promise<void> {
  const cwd = process.cwd()
  const files: string[] = []
  for (const root of ROOTS) {
    await collectTests(join(cwd, root), files)
  }
  files.sort()

  if (files.length === 0) {
    console.error('No unit test files found.')
    process.exit(1)
  }

  let failed = 0
  for (const file of files) {
    const label = relative(cwd, file)
    const result = spawnSync(process.execPath, [file], {
      cwd,
      stdio: 'inherit',
    })
    if (result.status !== 0) {
      console.error(`FAIL ${label} (exit ${result.status ?? 'signal'})`)
      failed++
    }
  }

  if (failed > 0) {
    console.error(`${failed} of ${files.length} unit test files failed.`)
    process.exit(1)
  }
  console.log(`All ${files.length} frontend unit test files passed.`)
}

void main().catch((error: unknown) => {
  console.error(error)
  process.exit(1)
})
