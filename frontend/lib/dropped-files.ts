/**
 * Extracts dropped files—including files nested inside dropped directories—from
 * a browser `DataTransfer`. Falls back to `dataTransfer.files` when the browser
 * or synthetic test event does not expose `webkitGetAsEntry`.
 */

const MAX_FOLDER_DEPTH = 16
const MAX_DROPPED_FILES = 500

const IGNORED_OS_FILES = new Set(['.DS_Store', 'Thumbs.db', 'desktop.ini'])

export interface FileSystemEntryLike {
  readonly isFile: boolean
  readonly isDirectory: boolean
  readonly name: string
  file?: (success: (file: File) => void, error?: (err: unknown) => void) => void
  createReader?: () => {
    readEntries: (success: (entries: FileSystemEntryLike[]) => void, error?: (err: unknown) => void) => void
  }
}

export interface DataTransferItemLike {
  webkitGetAsEntry?: () => FileSystemEntryLike | null
}

function readAllDirectoryEntries(entry: FileSystemEntryLike): Promise<FileSystemEntryLike[]> {
  if (!entry.createReader) return Promise.resolve([])
  const reader = entry.createReader()
  return new Promise((resolve) => {
    const collected: FileSystemEntryLike[] = []
    const readNext = () => {
      reader.readEntries(
        (batch) => {
          if (batch.length === 0) {
            resolve(collected)
            return
          }
          collected.push(...batch)
          if (collected.length >= MAX_DROPPED_FILES) {
            resolve(collected)
            return
          }
          readNext()
        },
        () => resolve(collected),
      )
    }
    readNext()
  })
}

function entryToFile(entry: FileSystemEntryLike): Promise<File | null> {
  if (!entry.file) return Promise.resolve(null)
  return new Promise((resolve) => {
    entry.file!(
      (file) => resolve(file),
      () => resolve(null),
    )
  })
}

/** Recursively walks `FileSystemEntry` items, skipping OS junk files and bounding depth/count. */
export async function collectEntriesFiles(
  entries: FileSystemEntryLike[],
  depth = 0,
  out: File[] = [],
): Promise<File[]> {
  if (depth > MAX_FOLDER_DEPTH || out.length >= MAX_DROPPED_FILES) return out
  for (const entry of entries) {
    if (out.length >= MAX_DROPPED_FILES) break
    if (entry.isFile) {
      if (IGNORED_OS_FILES.has(entry.name)) continue
      const file = await entryToFile(entry)
      if (file) out.push(file)
    } else if (entry.isDirectory && depth < MAX_FOLDER_DEPTH) {
      const children = await readAllDirectoryEntries(entry)
      await collectEntriesFiles(children, depth + 1, out)
    }
  }
  return out
}

/**
 * Snapshots `dataTransfer.items` synchronously (since browsers clear `items`
 * as soon as the `drop` handler yields) and recursively collects dropped files
 * and folders.
 */
export async function extractDroppedFiles(dataTransfer: DataTransfer | null | undefined): Promise<File[]> {
  if (!dataTransfer) return []
  const fallbackFiles = Array.from(dataTransfer.files ?? [])

  const rawItems = dataTransfer.items ? (Array.from(dataTransfer.items) as unknown as DataTransferItemLike[]) : []
  const entries: FileSystemEntryLike[] = []
  let hasDirectory = false
  for (const item of rawItems) {
    const entry = item.webkitGetAsEntry?.()
    if (!entry) continue
    entries.push(entry)
    if (entry.isDirectory) hasDirectory = true
  }

  // Only walk the async FileSystemEntry API when at least one folder was dropped;
  // for plain file drops, `dataTransfer.files` is immediate and works everywhere.
  if (!hasDirectory) return fallbackFiles
  const collected = await collectEntriesFiles(entries)
  return collected.length > 0 ? collected : fallbackFiles
}
