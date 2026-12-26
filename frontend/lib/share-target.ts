'use client'

/**
 * Reads what another app shared to Clyp. public/sw.js stores it in IndexedDB
 * and opens the send page with ?shared=1; this module takes it out once.
 */
const DB_NAME = 'clyp-share-target'
const STORE = 'pending'
const KEY = 'latest'
/** A share older than this was abandoned (the page never opened); ignore it. */
const MAX_AGE_MS = 10 * 60_000

export interface SharedContent {
  files: File[]
  text: string
}

interface PendingShare {
  files?: unknown[]
  title?: string
  text?: string
  url?: string
  savedAt?: number
}

/**
 * Joins the shared title, text and URL into one note. Apps often repeat the
 * URL inside the text, or the title at its start, so repeats are dropped.
 */
export function composeSharedText(title: string, text: string, url: string): string {
  const parts: string[] = []
  const cleanTitle = title.trim()
  const cleanText = text.trim()
  const cleanUrl = url.trim()
  if (cleanTitle && !cleanText.startsWith(cleanTitle)) parts.push(cleanTitle)
  if (cleanText) parts.push(cleanText)
  if (cleanUrl && !cleanText.includes(cleanUrl)) parts.push(cleanUrl)
  return parts.join('\n')
}

function openDatabase(): Promise<IDBDatabase> {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open(DB_NAME, 1)
    request.onupgradeneeded = () => request.result.createObjectStore(STORE)
    request.onsuccess = () => resolve(request.result)
    request.onerror = () => reject(request.error)
  })
}

/** Returns the pending share and deletes it, so a reload does not add the files twice. */
export async function takeSharedContent(now = Date.now()): Promise<SharedContent | null> {
  if (typeof indexedDB === 'undefined') return null
  const db = await openDatabase()
  try {
    const pending = await new Promise<PendingShare | undefined>((resolve, reject) => {
      const tx = db.transaction(STORE, 'readwrite')
      const store = tx.objectStore(STORE)
      const read = store.get(KEY)
      let value: PendingShare | undefined
      read.onsuccess = () => {
        value = read.result as PendingShare | undefined
        store.delete(KEY)
      }
      tx.oncomplete = () => resolve(value)
      tx.onerror = () => reject(tx.error)
      tx.onabort = () => reject(tx.error)
    })
    if (!pending || typeof pending.savedAt !== 'number' || now - pending.savedAt > MAX_AGE_MS) return null
    const files = (pending.files ?? []).filter((value): value is File => value instanceof File)
    const text = composeSharedText(pending.title ?? '', pending.text ?? '', pending.url ?? '')
    if (files.length === 0 && text === '') return null
    return { files, text }
  } finally {
    db.close()
  }
}
