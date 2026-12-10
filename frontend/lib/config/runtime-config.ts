export const APP_BASE_PATH = process.env.NEXT_PUBLIC_CLYP_BASE_PATH ?? ''
export const RUNTIME_CONFIG_PATH = `${APP_BASE_PATH}/clyp-config.json`

export function appPath(path: string): string {
  return `${APP_BASE_PATH}${path.startsWith('/') ? path : `/${path}`}`
}

export type Deployment = 'cloud' | 'local'
export type Transport = 'http'

export interface RuntimeConfig {
  schemaVersion: 1
  deployment: Deployment
  apiBasePath: string
  transport: Transport
}

export class RuntimeConfigError extends Error {
  constructor(message: string) {
    super(message)
    this.name = 'RuntimeConfigError'
  }
}

const CONFIG_KEYS = new Set(['schemaVersion', 'deployment', 'apiBasePath', 'transport'])
const DEPLOYMENTS: readonly Deployment[] = ['cloud', 'local']
const TRANSPORTS: readonly Transport[] = ['http']
/** Relative, same-origin path segments only: no scheme, host, query, or traversal. */
const API_BASE_PATH_PATTERN = /^(\/[A-Za-z0-9._~-]+)*$/

export function parseRuntimeConfig(raw: unknown): RuntimeConfig {
  if (typeof raw !== 'object' || raw === null || Array.isArray(raw)) {
    throw new RuntimeConfigError('The deployment configuration is not a JSON object.')
  }
  const record = raw as Record<string, unknown>

  for (const key of Object.keys(record)) {
    if (!CONFIG_KEYS.has(key)) throw new RuntimeConfigError(`Unknown configuration key: ${key}.`)
  }
  if (record.schemaVersion !== 1) throw new RuntimeConfigError('Unsupported configuration schema version.')
  if (!DEPLOYMENTS.includes(record.deployment as Deployment)) {
    throw new RuntimeConfigError('Unknown deployment type.')
  }
  if (typeof record.apiBasePath !== 'string' || !API_BASE_PATH_PATTERN.test(record.apiBasePath)) {
    throw new RuntimeConfigError('The API base path must be a same-origin relative path.')
  }
  if (!TRANSPORTS.includes(record.transport as Transport)) {
    throw new RuntimeConfigError('Unknown transport.')
  }

  return {
    schemaVersion: 1,
    deployment: record.deployment as Deployment,
    apiBasePath: record.apiBasePath,
    transport: record.transport as Transport,
  }
}

export async function loadRuntimeConfig(): Promise<RuntimeConfig> {
  const response = await fetch(RUNTIME_CONFIG_PATH, {
    cache: 'no-cache',
    headers: { Accept: 'application/json' },
  }).catch(() => {
    throw new RuntimeConfigError('The deployment configuration could not be reached.')
  })
  if (!response.ok) throw new RuntimeConfigError('The deployment configuration is missing.')

  const raw: unknown = await response.json().catch(() => {
    throw new RuntimeConfigError('The deployment configuration is not valid JSON.')
  })
  return parseRuntimeConfig(raw)
}
