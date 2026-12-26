import assert from 'node:assert/strict'
import { composeSharedText } from './share-target'

assert.equal(composeSharedText('', '', ''), '')
assert.equal(composeSharedText('Title', 'Body', 'https://example.com'), 'Title\nBody\nhttps://example.com')
// The URL is already in the text.
assert.equal(composeSharedText('', 'Look https://example.com/a', 'https://example.com/a'), 'Look https://example.com/a')
// The text already starts with the title.
assert.equal(composeSharedText('News', 'News: something happened', ''), 'News: something happened')
// Only a URL.
assert.equal(composeSharedText('  ', '', ' https://example.com '), 'https://example.com')

console.log('share-target tests passed')
