import assert from 'node:assert/strict'
import { formatRemainingTime } from './format'

const now = Date.parse('2026-12-10T00:00:00Z')

assert.equal(formatRemainingTime('2026-12-17T00:00:00Z', now), '7 days left')
assert.equal(formatRemainingTime('2026-12-13T00:00:00Z', now), '3 days left')
assert.equal(formatRemainingTime('2026-12-10T02:00:00Z', now), '2 hours left')
assert.equal(formatRemainingTime('2026-12-09T23:59:59Z', now), 'Expired')
