import assert from 'node:assert/strict'
import { collectEntriesFiles, type FileSystemEntryLike } from './dropped-files'

function fileEntry(name: string, content = 'x'): FileSystemEntryLike {
  return {
    isFile: true,
    isDirectory: false,
    name,
    file: (ok) => ok(new File([content], name, { type: 'text/plain' })),
  }
}

function dirEntry(name: string, batches: FileSystemEntryLike[][]): FileSystemEntryLike {
  return {
    isFile: false,
    isDirectory: true,
    name,
    createReader: () => {
      let idx = 0
      return {
        readEntries: (ok) => {
          if (idx >= batches.length) {
            ok([])
            return
          }
          ok(batches[idx++])
        },
      }
    },
  }
}

async function main() {
  // Multi-batch directory (like Chromium returning <= 100 entries per readEntries call) + nested folder + OS junk.
  const tree: FileSystemEntryLike[] = [
    fileEntry('top.txt', 'hello'),
    dirEntry('photos', [
      [fileEntry('a.jpg', 'img1'), fileEntry('.DS_Store', 'junk')],
      [fileEntry('b.jpg', 'img2'), dirEntry('nested', [[fileEntry('c.png', 'img3'), fileEntry('Thumbs.db', 'junk')]])],
    ]),
  ]

  const files = await collectEntriesFiles(tree)
  assert.deepEqual(
    files.map((f) => f.name),
    ['top.txt', 'a.jpg', 'b.jpg', 'c.png'],
  )
  assert.equal(await files[0].text(), 'hello')
  assert.equal(await files[3].text(), 'img3')
  console.log('dropped-files tests passed')
}

void main()
