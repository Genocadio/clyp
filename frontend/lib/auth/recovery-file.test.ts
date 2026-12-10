import assert from 'node:assert/strict'
import { buildRecoveryFile, parseRecoveryFile, RecoveryFileError } from './recovery-file'

const shareID = 'shr_abcdefghijklmnopqrstuv2345'
const managementKey = `clyp_${'a'.repeat(43)}`

async function checksum(expiresAt: string): Promise<string> {
  const payload = ['clyp-management-recovery-v1', shareID, managementKey, expiresAt].join('\n')
  const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(payload))
  return Array.from(new Uint8Array(digest), (byte) => byte.toString(16).padStart(2, '0')).join('')
}

async function run() {
  const expiresAt = '2027-01-01T00:00:00Z'
  const contents = buildRecoveryFile(shareID, managementKey, expiresAt, await checksum(expiresAt))
  assert.equal(
    await checksum('2026-12-10T00:00:00Z'),
    '16a19bc1e222d9502300d3381a28cadede9e8989b6e77da44e13e396cc65f394',
  )

  const parsed = await parseRecoveryFile(contents, Date.parse('2026-12-10T00:00:00Z'))
  assert.equal(parsed.share_id, shareID)
  assert.equal(parsed.management_key, managementKey)
  assert.equal(parsed.management_expires_at, expiresAt)

  const changed = contents.replace(managementKey, `clyp_${'b'.repeat(43)}`)
  await assert.rejects(
    () => parseRecoveryFile(changed),
    (error: unknown) => error instanceof RecoveryFileError && error.code === 'file_checksum',
  )

  const expiredAt = '2026-12-09T00:00:00Z'
  const expired = buildRecoveryFile(shareID, managementKey, expiredAt, await checksum(expiredAt))
  await assert.rejects(
    () => parseRecoveryFile(expired, Date.parse('2026-12-10T00:00:00Z')),
    (error: unknown) => error instanceof RecoveryFileError && error.code === 'file_expired',
  )
}

void run().catch((error: unknown) => {
  console.error(error)
  process.exitCode = 1
})
