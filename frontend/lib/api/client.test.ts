import assert from 'node:assert/strict'
import { createApiClient } from './client'

async function run() {
  const shareClient = createApiClient('/api', async () => Response.json({
    share: {
      id: 'shr_abcdefghijklmnopqrstuv2345',
      status: 'ACTIVE',
      created_at: '2026-12-10T00:00:00Z',
      lifetime_seconds: 3600,
      activated_at: '2026-12-10T00:00:00Z',
      expires_at: '2026-12-10T01:00:00Z',
      upload_deadline: null,
      pin_set: false,
    },
  }))
  const { share } = await shareClient.getShare('shr_abcdefghijklmnopqrstuv2345', 'clyp_token')
  assert.equal(share.status, 'active')

  const resolveClient = createApiClient('/api', async () => Response.json({
    share_id: 'shr_abcdefghijklmnopqrstuv2345',
    share_status: 'ACTIVE',
    expires_at: '2026-12-10T01:00:00Z',
    code_expires_at: '2026-12-10T00:10:00Z',
    requires_pin: false,
    requires_approval: true,
  }))
  const resolved = await resolveClient.resolveCode('12345678')
  assert.equal(resolved.share.status, 'active')

  const uploadClient = createApiClient('/api', async () => Response.json({
    uploads: [{
      id: 'upl_abcdefghijkl',
      share_id: 'shr_abcdefghijklmnopqrstuv2345',
      name: 'file.txt',
      content_type: 'text/plain',
      size: 4,
      offset: 2,
      status: 'IN_PROGRESS',
      deadline: null,
      created_at: '2026-12-10T00:00:00Z',
    }],
  }))
  const { uploads } = await uploadClient.listUploads('shr_abcdefghijklmnopqrstuv2345', 'clyp_token')
  assert.equal(uploads[0]?.status, 'in_progress')
}

void run().catch((error: unknown) => {
  console.error(error)
  process.exitCode = 1
})
