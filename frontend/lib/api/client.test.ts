import assert from 'node:assert/strict'
import { createApiClient } from './client'

async function run() {
  const shareClient = createApiClient('/api', async () => Response.json({
    share: {
      id: 'shr_abcdefghijkl',
      status: 'ACTIVE',
      created_at: '2026-12-10T00:00:00Z',
      lifetime_seconds: 3600,
      activated_at: '2026-12-10T00:00:00Z',
      expires_at: '2026-12-10T01:00:00Z',
      upload_deadline: null,
      pin_set: false,
    },
  }))
  const { share } = await shareClient.getShare('shr_abcdefghijkl', 'clyp_token')
  assert.equal(share.status, 'active')

  const uploadClient = createApiClient('/api', async () => Response.json({
    uploads: [{
      id: 'upl_abcdefghijkl',
      share_id: 'shr_abcdefghijkl',
      name: 'file.txt',
      content_type: 'text/plain',
      size: 4,
      offset: 2,
      status: 'IN_PROGRESS',
      deadline: null,
      created_at: '2026-12-10T00:00:00Z',
    }],
  }))
  const { uploads } = await uploadClient.listUploads('shr_abcdefghijkl', 'clyp_token')
  assert.equal(uploads[0]?.status, 'in_progress')
}

void run().catch((error: unknown) => {
  console.error(error)
  process.exitCode = 1
})
