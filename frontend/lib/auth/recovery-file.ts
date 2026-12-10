import { MANAGEMENT_KEY_PATTERN, SHARE_ID_PATTERN } from '@/lib/validation'

export const RECOVERY_FILE_FORMAT = 'clyp-management-recovery'
export const RECOVERY_FILE_EXTENSION = '.cls'
export const RECOVERY_FILE_MIME = 'application/vnd.clyp.management-recovery+json'
export const MAX_RECOVERY_FILE_BYTES = 16 * 1024

export interface ManagementRecoveryFile {
  format: typeof RECOVERY_FILE_FORMAT
  version: 1
  share_id: string
  management_key: string
  management_expires_at: string
  integrity_hash: string
}

export type RecoveryFileErrorCode = 'file_invalid' | 'file_expired' | 'file_checksum' | 'checksum_unavailable'

export class RecoveryFileError extends Error {
  constructor(readonly code: RecoveryFileErrorCode, message: string) {
    super(message)
    this.name = 'RecoveryFileError'
  }
}

export function buildRecoveryFile(
  shareId: string,
  managementKey: string,
  managementExpiresAt: string,
  integrityHash: string,
): string {
  const file: ManagementRecoveryFile = {
    format: RECOVERY_FILE_FORMAT,
    version: 1,
    share_id: shareId,
    management_key: managementKey,
    management_expires_at: managementExpiresAt,
    integrity_hash: integrityHash,
  }
  return `${JSON.stringify(file, null, 2)}\n`
}

export async function parseRecoveryFile(contents: string, now = Date.now()): Promise<ManagementRecoveryFile> {
  if (contents.length > MAX_RECOVERY_FILE_BYTES) {
    throw new RecoveryFileError('file_invalid', 'This recovery file is too large.')
  }

  let value: unknown
  try {
    value = JSON.parse(contents)
  } catch {
    throw new RecoveryFileError('file_invalid', 'This is not a valid Clyp recovery file.')
  }

  if (!value || typeof value !== 'object') {
    throw new RecoveryFileError('file_invalid', 'This is not a valid Clyp recovery file.')
  }

  const file = value as Partial<ManagementRecoveryFile>
  if (
    file.format !== RECOVERY_FILE_FORMAT ||
    file.version !== 1 ||
    typeof file.share_id !== 'string' ||
    !SHARE_ID_PATTERN.test(file.share_id) ||
    typeof file.management_key !== 'string' ||
    !MANAGEMENT_KEY_PATTERN.test(file.management_key) ||
    typeof file.management_expires_at !== 'string' ||
    !Number.isFinite(Date.parse(file.management_expires_at)) ||
    typeof file.integrity_hash !== 'string' ||
    !/^[a-f0-9]{64}$/.test(file.integrity_hash)
  ) {
    throw new RecoveryFileError('file_invalid', 'This is not a valid Clyp recovery file.')
  }

  if (!globalThis.crypto?.subtle) {
    throw new RecoveryFileError('checksum_unavailable', 'This browser cannot verify the recovery file.')
  }

  const payload = [
    'clyp-management-recovery-v1',
    file.share_id,
    file.management_key,
    file.management_expires_at,
  ].join('\n')
  const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(payload))
  const actualHash = Array.from(new Uint8Array(digest), (byte) => byte.toString(16).padStart(2, '0')).join('')
  if (actualHash !== file.integrity_hash) {
    throw new RecoveryFileError('file_checksum', 'This recovery file is incomplete or has been changed.')
  }

  if (Date.parse(file.management_expires_at) <= now) {
    throw new RecoveryFileError('file_expired', 'This management key has expired. The backend was not contacted.')
  }

  return file as ManagementRecoveryFile
}
