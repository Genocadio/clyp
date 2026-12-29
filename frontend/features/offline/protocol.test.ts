import assert from 'node:assert/strict'
import { cleanFileName, parseControlMessage } from './protocol'

const HASH = 'a'.repeat(64)
const start = (extra: Record<string, unknown> = {}) =>
  JSON.stringify({ t: 'start', id: 'abc-123', name: 'photo.jpg', size: 10, type: 'image/jpeg', ...extra })
const end = (extra: Record<string, unknown> = {}) => JSON.stringify({ t: 'end', id: 'abc', sha256: HASH, ...extra })

assert.deepEqual(parseControlMessage(start()), {
  t: 'start', id: 'abc-123', name: 'photo.jpg', size: 10, type: 'image/jpeg',
})
assert.deepEqual(parseControlMessage(end()), { t: 'end', id: 'abc', sha256: HASH })
assert.deepEqual(parseControlMessage('{"t":"abort","id":"abc"}'), { t: 'abort', id: 'abc' })
// Native block-root checking, announced in hello and chosen per file.
assert.deepEqual(parseControlMessage('{"t":"hello","root":true}'), { t: 'hello', root: true })
assert.deepEqual(parseControlMessage('{"t":"hello","root":false}'), { t: 'hello', root: false })
assert.equal(parseControlMessage('{"t":"hello"}'), null)
assert.equal(parseControlMessage('{"t":"hello","root":"yes"}'), null)
assert.deepEqual(parseControlMessage(start({ check: 'root' })), {
  t: 'start', id: 'abc-123', name: 'photo.jpg', size: 10, type: 'image/jpeg', check: 'root',
})
assert.equal(parseControlMessage(start({ check: 'md5' })), null)
const endRoot = JSON.stringify({ t: 'end', id: 'abc', root: HASH })
assert.deepEqual(parseControlMessage(endRoot), { t: 'end', id: 'abc', root: HASH })
assert.equal(parseControlMessage(JSON.stringify({ t: 'end', id: 'abc', root: HASH, sha256: HASH })), null) // both
assert.equal(parseControlMessage(JSON.stringify({ t: 'end', id: 'abc', root: 'xyz' })), null)
assert.equal(parseControlMessage(JSON.stringify({ t: 'end', id: 'abc', root: 'xyz', sha256: HASH })), null)
assert.deepEqual(parseControlMessage('{"t":"result","id":"abc","ok":true}'), { t: 'result', id: 'abc', ok: true })

for (const bad of [
  'not json',
  'null',
  '[]',
  start({ size: '5' }), // string size
  start({ size: -1 }),
  start({ size: 1.5 }),
  start({ size: 2 ** 60 }),
  end({ sha256: undefined }), // unverifiable
  end({ sha256: '' }),
  end({ sha256: 'xyz' }),
  end({ sha256: HASH.toUpperCase() }),
  start({ id: 5 }),
  start({ id: '' }),
  start({ id: 'x'.repeat(65) }),
  start({ id: '<script>' }),
  start({ name: 42 }),
  '{"t":"result","id":"abc","ok":"yes"}',
  '{"t":"other","id":"abc"}',
  JSON.stringify({ t: 'end', id: 'abc', pad: 'x'.repeat(5000) }),
]) {
  assert.equal(parseControlMessage(bad), null, `rejects ${bad.slice(0, 60)}`)
}

assert.equal(cleanFileName('invoice\u202Egpj.exe'), 'invoicegpj.exe')
assert.equal(cleanFileName('a\u0000b\nc.txt'), 'abc.txt')
assert.equal(cleanFileName('../../etc/passwd'), '.._.._etc_passwd')
assert.equal(cleanFileName('..'), 'file')
assert.equal(cleanFileName('   '), 'file')
assert.equal(cleanFileName('x'.repeat(300)).length, 255)
assert.equal(parseControlMessage(start({ name: 'evil\u202Etxt.exe' }))?.t, 'start')

console.log('offline protocol tests passed')
