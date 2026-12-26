import assert from 'node:assert/strict'
import { checkAccessCode, checkDigit, dammValid, formatAccessCode } from './damm'

assert.equal(checkDigit('572'), '4') // the published example
assert.ok(dammValid('5724'))
assert.equal(checkDigit('123456'), '6') // same as the Go tests use
assert.ok(dammValid('1234566'))
assert.equal(checkDigit('12a'), null)

// Every single-digit error and adjacent swap is caught, over many codes.
for (let n = 0; n < 1_000_000; n += 7919) {
  const base = String(n).padStart(6, '0')
  const code = base + checkDigit(base)
  assert.ok(dammValid(code))
  for (let i = 0; i < code.length; i++) {
    for (let d = 0; d <= 9; d++) {
      if (String(d) === code[i]) continue
      assert.ok(!dammValid(code.slice(0, i) + d + code.slice(i + 1)), `single error in ${code}`)
    }
    if (i + 1 < code.length && code[i] !== code[i + 1]) {
      const swapped = code.slice(0, i) + code[i + 1] + code[i] + code.slice(i + 2)
      assert.ok(!dammValid(swapped), `swap in ${code}`)
    }
  }
}

assert.equal(checkAccessCode('1234566'), 'valid')
assert.equal(checkAccessCode(' 1234566 '), 'valid')
assert.equal(checkAccessCode('1234567'), 'typo')
assert.equal(checkAccessCode('1243566'), 'typo')
assert.equal(checkAccessCode('123456'), 'legacy')
assert.equal(checkAccessCode('12345'), 'incomplete')
assert.equal(checkAccessCode('12a4566'), 'typo')
assert.equal(formatAccessCode('1234566'), '123 4566')
assert.equal(formatAccessCode('123456'), '123 456')

console.log('damm tests passed')
assert.equal(formatAccessCode('abcdefg'), 'abcdefg')
