/*
 * Clyp service worker.
 *
 * 1. Share target: when someone shares files or text to Clyp from another app,
 *    the browser POSTs them to "share-target/". This worker keeps them in
 *    IndexedDB and opens the send page, which picks them up.
 * 2. Offline: the "offline/" page (direct transfer by scanning codes, no
 *    server) and the hashed _next/static files it needs are cached, so it opens
 *    with no internet. A page navigation that fails offline shows it.
 *
 * Nothing else is cached: API calls, runtime config and pages always come from
 * the network, so they are never stale.
 */
const DB_NAME = 'clyp-share-target'
const STORE = 'pending'
const KEY = 'latest'
const SHELL_CACHE = 'clyp-shell-v1'
const SHELL_REFRESH_MS = 60 * 60 * 1000
let lastShellRefresh = 0

function scoped(path) {
  return new URL(path, self.registration.scope).toString()
}

/** Caches the offline page and every _next/static file its HTML references. */
async function cacheShell() {
  lastShellRefresh = Date.now()
  const cache = await caches.open(SHELL_CACHE)
  const pageURL = scoped('offline/')
  const response = await fetch(pageURL, { cache: 'no-cache' })
  if (!response.ok) return
  const html = await response.clone().text()
  const assets = new Set()
  for (const match of html.matchAll(/(?:src|href)="([^"]*\/_next\/static\/[^"]+)"/g)) {
    assets.add(new URL(match[1].replace(/&amp;/g, '&'), pageURL).toString())
  }
  for (const extra of ['site.webmanifest', 'favicon.svg', 'icon-192.png']) assets.add(scoped(extra))
  await Promise.all(
    [...assets].map(async (url) => {
      if (await cache.match(url)) return
      const asset = await fetch(url)
      if (asset.ok) await cache.put(url, asset)
    }),
  )
  await cache.put(pageURL, response)
  // Drop build files from earlier deploys that the current offline page no longer uses.
  for (const request of await cache.keys()) {
    if (request.url !== pageURL && !assets.has(request.url)) await cache.delete(request)
  }
}

self.addEventListener('install', (event) => {
  event.waitUntil(cacheShell().catch(() => undefined).then(() => self.skipWaiting()))
})

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) => Promise.all(keys.filter((key) => key.startsWith('clyp-shell-') && key !== SHELL_CACHE).map((key) => caches.delete(key))))
      .then(() => self.clients.claim()),
  )
})

function openDatabase() {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open(DB_NAME, 1)
    request.onupgradeneeded = () => request.result.createObjectStore(STORE)
    request.onsuccess = () => resolve(request.result)
    request.onerror = () => reject(request.error)
  })
}

async function savePending(entry) {
  const db = await openDatabase()
  try {
    await new Promise((resolve, reject) => {
      const tx = db.transaction(STORE, 'readwrite')
      tx.objectStore(STORE).put(entry, KEY)
      tx.oncomplete = () => resolve()
      tx.onerror = () => reject(tx.error)
      tx.onabort = () => reject(tx.error)
    })
  } finally {
    db.close()
  }
}

function field(form, name) {
  const value = form.get(name)
  return typeof value === 'string' ? value : ''
}

async function handleShare(request) {
  const target = new URL('create/', self.registration.scope)
  // The OS share sheet sends Sec-Fetch-Site: none. A form on another site must
  // not be able to fill the send page with its own files or text.
  const site = request.headers.get('sec-fetch-site')
  if (site === 'cross-site' || site === 'same-site') {
    target.searchParams.set('shared', 'failed')
    return Response.redirect(target.toString(), 303)
  }
  try {
    const form = await request.formData()
    const files = form.getAll('files').filter((value) => typeof value === 'object' && value !== null && 'size' in value)
    await savePending({
      files,
      title: field(form, 'title'),
      text: field(form, 'text'),
      url: field(form, 'url'),
      savedAt: Date.now(),
    })
    target.searchParams.set('shared', '1')
  } catch {
    target.searchParams.set('shared', 'failed')
  }
  return Response.redirect(target.toString(), 303)
}

/** Hashed build files never change, so the cached copy is always right. */
async function cacheFirst(request) {
  const cached = await caches.match(request)
  if (cached) return cached
  const response = await fetch(request)
  if (response.ok && response.type === 'basic') {
    const copy = response.clone()
    caches.open(SHELL_CACHE).then((cache) => cache.put(request, copy)).catch(() => undefined)
  }
  return response
}

async function navigate(event) {
  try {
    const response = await fetch(event.request)
    // Keep the offline page current while online, at most once an hour.
    if (Date.now() - lastShellRefresh > SHELL_REFRESH_MS) event.waitUntil(cacheShell().catch(() => undefined))
    return response
  } catch (error) {
    const offline = await caches.match(scoped('offline/'))
    if (offline) return offline
    throw error
  }
}

self.addEventListener('fetch', (event) => {
  const request = event.request
  const url = new URL(request.url)
  const scope = new URL(self.registration.scope)
  if (url.origin !== scope.origin || !url.pathname.startsWith(scope.pathname)) return

  if (request.method === 'POST') {
    if (url.pathname === new URL('share-target/', scope).pathname) event.respondWith(handleShare(request))
    return
  }
  if (request.method !== 'GET') return
  if (url.pathname.startsWith(new URL('_next/static/', scope).pathname)) {
    event.respondWith(cacheFirst(request))
    return
  }
  if (request.mode === 'navigate') event.respondWith(navigate(event))
})
