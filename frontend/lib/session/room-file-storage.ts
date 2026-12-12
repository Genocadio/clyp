export interface PersistedReceivedFile {
  id: string
  name: string
  fromID: string
  blob: Blob
  sha256: string
  receivedAt?: number
}

interface RoomFileRecord {
  key: string
  roomID: string
  direction: 'outgoing' | 'received'
  expiresAt: number
  position?: number
  file?: File
  received?: PersistedReceivedFile
}

const DATABASE_NAME = 'clyp-room-files'
const STORE_NAME = 'files'
const ROOM_FILE_TTL_MS = 20 * 60 * 1000

let databasePromise: Promise<IDBDatabase> | null = null

function openDatabase(): Promise<IDBDatabase> {
  if (typeof indexedDB === 'undefined') {
    return Promise.reject(new Error('This browser does not support local room-file storage.'))
  }
  if (databasePromise) return databasePromise

  const pending = new Promise<IDBDatabase>((resolve, reject) => {
    const request = indexedDB.open(DATABASE_NAME, 1)
    request.onupgradeneeded = () => {
      const database = request.result
      if (database.objectStoreNames.contains(STORE_NAME)) return
      const store = database.createObjectStore(STORE_NAME, { keyPath: 'key' })
      store.createIndex('roomID', 'roomID')
      store.createIndex('expiresAt', 'expiresAt')
    }
    request.onsuccess = () => resolve(request.result)
    request.onerror = () => reject(request.error ?? new Error('Could not open local room-file storage.'))
    request.onblocked = () => reject(new Error('Local room-file storage is blocked by another tab.'))
  })
  const pendingWithReset = pending.catch((error: unknown) => {
    databasePromise = null
    throw error
  })
  databasePromise = pendingWithReset
  return pendingWithReset
}

function writeRecords(records: RoomFileRecord[]): Promise<void> {
  return openDatabase().then((database) => new Promise((resolve, reject) => {
    const transaction = database.transaction(STORE_NAME, 'readwrite')
    const store = transaction.objectStore(STORE_NAME)
    for (const record of records) store.put(record)
    transaction.oncomplete = () => resolve()
    transaction.onerror = () => reject(transaction.error ?? new Error('Could not save room files locally.'))
    transaction.onabort = () => reject(transaction.error ?? new Error('Saving room files locally was aborted.'))
  }))
}

function readRoomRecords(roomID: string): Promise<RoomFileRecord[]> {
  return openDatabase().then((database) => new Promise((resolve, reject) => {
    const transaction = database.transaction(STORE_NAME, 'readonly')
    const request = transaction.objectStore(STORE_NAME).index('roomID').getAll(roomID)
    request.onsuccess = () => resolve(request.result as RoomFileRecord[])
    request.onerror = () => reject(request.error ?? new Error('Could not read local room files.'))
    transaction.onabort = () => reject(transaction.error ?? new Error('Reading local room files was aborted.'))
  }))
}

function randomRecordID(): string {
  if (typeof globalThis.crypto?.randomUUID === 'function') {
    return globalThis.crypto.randomUUID()
  }
  const bytes = new Uint8Array(16)
  if (typeof globalThis.crypto?.getRandomValues === 'function') {
    globalThis.crypto.getRandomValues(bytes)
  } else {
    for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256)
  }
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}

export async function saveOutgoingRoomFiles(roomID: string, files: File[]): Promise<void> {
  const existing = await readRoomRecords(roomID)
  let position = existing.reduce((highest, record) => Math.max(highest, record.position ?? -1), -1) + 1
  const expiresAt = Date.now() + ROOM_FILE_TTL_MS
  await writeRecords(files.map((file) => ({
    key: `${roomID}:outgoing:${randomRecordID()}`,
    roomID,
    direction: 'outgoing',
    expiresAt,
    position: position++,
    file,
  })))
}

export async function saveReceivedRoomFile(roomID: string, file: PersistedReceivedFile): Promise<void> {
  await writeRecords([{
    key: `${roomID}:received:${file.id}`,
    roomID,
    direction: 'received',
    expiresAt: Date.now() + ROOM_FILE_TTL_MS,
    received: file,
  }])
}

export async function retainRoomFilesUntil(roomID: string, expiresAt: number): Promise<void> {
  const records = await readRoomRecords(roomID)
  await writeRecords(records.map((record) => ({ ...record, expiresAt: Math.max(record.expiresAt, expiresAt) })))
}

export async function loadOutgoingRoomFiles(roomID: string): Promise<File[]> {
  const records = await readRoomRecords(roomID)
  return records
    .filter((record): record is RoomFileRecord & { file: File } =>
      record.direction === 'outgoing' && record.expiresAt > Date.now() && !!record.file,
    )
    .sort((left, right) => (left.position ?? 0) - (right.position ?? 0))
    .map((record) => record.file)
}

export async function loadReceivedRoomFiles(roomID: string): Promise<PersistedReceivedFile[]> {
  const records = await readRoomRecords(roomID)
  return records
    .filter((record): record is RoomFileRecord & { received: PersistedReceivedFile } =>
      record.direction === 'received' && record.expiresAt > Date.now() && !!record.received,
    )
    .map((record) => record.received)
}

export async function clearRoomFiles(roomID: string): Promise<void> {
  if (typeof indexedDB === 'undefined') return
  const database = await openDatabase()
  await new Promise<void>((resolve, reject) => {
    const transaction = database.transaction(STORE_NAME, 'readwrite')
    const store = transaction.objectStore(STORE_NAME)
    const request = store.index('roomID').openCursor(IDBKeyRange.only(roomID))
    request.onsuccess = () => {
      const cursor = request.result
      if (!cursor) return
      cursor.delete()
      cursor.continue()
    }
    request.onerror = () => reject(request.error ?? new Error('Could not clear local room files.'))
    transaction.oncomplete = () => resolve()
    transaction.onerror = () => reject(transaction.error ?? new Error('Could not clear local room files.'))
    transaction.onabort = () => reject(transaction.error ?? new Error('Clearing local room files was aborted.'))
  })
}

export async function purgeExpiredRoomFiles(): Promise<void> {
  const database = await openDatabase()
  await new Promise<void>((resolve, reject) => {
    const transaction = database.transaction(STORE_NAME, 'readwrite')
    const store = transaction.objectStore(STORE_NAME)
    const request = store.index('expiresAt').openCursor(IDBKeyRange.upperBound(Date.now()))
    request.onsuccess = () => {
      const cursor = request.result
      if (!cursor) return
      cursor.delete()
      cursor.continue()
    }
    request.onerror = () => reject(request.error ?? new Error('Could not clear expired local room files.'))
    transaction.oncomplete = () => resolve()
    transaction.onerror = () => reject(transaction.error ?? new Error('Could not clear expired local room files.'))
    transaction.onabort = () => reject(transaction.error ?? new Error('Clearing expired local room files was aborted.'))
  })
}
