import { ApiError } from '@/lib/api/client'

export interface ErrorCopy {
  title: string
  message: string
  retryable: boolean
}

const COPY_BY_CODE: Record<string, ErrorCopy> = {
  network_error: {
    title: 'Connection problem',
    message: 'Clyp could not be reached. Check your connection, then try again.',
    retryable: true,
  },
  code_not_found: {
    title: 'Code not valid',
    message: 'That code is not valid for this share. Check the code or ask the sender for a new one.',
    retryable: false,
  },
  code_expired: {
    title: 'Code expired',
    message: 'This code has expired. Ask the sender for a new code.',
    retryable: false,
  },
  share_expired: {
    title: 'Share expired',
    message: 'This share has expired and is no longer available.',
    retryable: false,
  },
  share_unavailable: {
    title: 'Share unavailable',
    message: 'This share is no longer available.',
    retryable: false,
  },
  share_not_found: {
    title: 'Share not found',
    message: 'We could not find that share. It may have been deleted.',
    retryable: false,
  },
  approval_required: {
    title: 'Waiting for approval',
    message: 'The sender needs to approve access before you can continue.',
    retryable: false,
  },
  approval_not_required: {
    title: 'No request needed',
    message: 'This code does not need approval. Continue with the PIN, if one is set.',
    retryable: false,
  },
  pin_required: {
    title: 'PIN required',
    message: 'Enter the PIN the sender gave you.',
    retryable: false,
  },
  pin_invalid: {
    title: 'Incorrect PIN',
    message: 'That PIN is not correct. Check it and try again.',
    retryable: false,
  },
  too_many_attempts: {
    title: 'Too many attempts',
    message: 'Too many incorrect attempts. Wait a few minutes before trying again.',
    retryable: true,
  },
  too_many_requests: {
    title: 'Too many requests',
    message: 'Too many requests were sent. Wait a moment, then try again.',
    retryable: true,
  },
  too_many_downloads: {
    title: 'Too many downloads open',
    message: 'Finish or cancel another download before starting this one.',
    retryable: false,
  },
  too_many_uploads: {
    title: 'Too many uploads open',
    message: 'Finish or abort an unfinished upload before starting another.',
    retryable: false,
  },
  session_expired: {
    title: 'Access ended',
    message: 'Your access to this share has ended. Enter the code again to continue.',
    retryable: false,
  },
  request_not_found: {
    title: 'Request not found',
    message: 'This access request is no longer available. Request access again.',
    retryable: false,
  },
  request_not_pending: {
    title: 'Request already decided',
    message: 'This request was already approved or rejected, or it has expired.',
    retryable: false,
  },
  lease_expired: {
    title: 'Download expired',
    message: 'This download has expired. Start the download again.',
    retryable: false,
  },
  lease_closed: {
    title: 'Download already finished',
    message: 'This download was already finished or cancelled.',
    retryable: false,
  },
  lease_not_found: {
    title: 'Download not found',
    message: 'This download is no longer available. Start it again.',
    retryable: false,
  },
  incomplete_download: {
    title: 'Download incomplete',
    message: 'The file did not arrive completely, so it was not recorded as downloaded. Try again.',
    retryable: true,
  },
  offset_mismatch: {
    title: 'Upload position changed',
    message: 'The server has a different upload position. Refresh the upload status before continuing.',
    retryable: true,
  },
  upload_incomplete: {
    title: 'Upload not finished',
    message: 'Send every part of the file before completing the upload.',
    retryable: false,
  },
  upload_closed: {
    title: 'Upload no longer active',
    message: 'This upload is no longer in progress.',
    retryable: false,
  },
  upload_expired: {
    title: 'Upload window closed',
    message: 'The upload window for this share has closed. Start a new share to send the file.',
    retryable: false,
  },
  share_not_pending: {
    title: 'Settings are locked',
    message: 'Lifetime and PIN can only change before the first upload finishes.',
    retryable: false,
  },
  share_not_active: {
    title: 'Share not active yet',
    message: 'Access codes can be created after the first file or note finishes uploading.',
    retryable: false,
  },
  share_not_accepting: {
    title: 'Share closed',
    message: 'This share no longer accepts new content.',
    retryable: false,
  },
  share_expired_for_content: {
    title: 'Share expired',
    message: 'This share has expired and no longer accepts content.',
    retryable: false,
  },
  item_limit: {
    title: 'Share is full',
    message: 'This share has reached its item limit.',
    retryable: false,
  },
  file_too_large: {
    title: 'File too large',
    message: 'This file is larger than the 1 GB upload limit.',
    retryable: false,
  },
  text_too_large: {
    title: 'Note too long',
    message: 'Text notes can be up to 100,000 bytes.',
    retryable: false,
  },
  invalid_pin: {
    title: 'Invalid PIN',
    message: 'A PIN must be 4 to 8 digits.',
    retryable: false,
  },
  invalid_lifetime: {
    title: 'Invalid lifetime',
    message: 'Choose a lifetime between 1 hour and 24 hours.',
    retryable: false,
  },
  invalid_name: {
    title: 'Invalid name',
    message: 'Check the name and try again.',
    retryable: false,
  },
  invalid_field: {
    title: 'Check your input',
    message: 'Some information is missing or too long.',
    retryable: false,
  },
  lifetime_limit: {
    title: 'Lifetime limit reached',
    message: 'This share cannot be extended any further.',
    retryable: false,
  },
  missing_credentials: {
    title: 'Key required',
    message: 'Enter the management key for this share.',
    retryable: false,
  },
  invalid_credentials: {
    title: 'Key not recognised',
    message: 'That management key does not match a share. Check it and try again.',
    retryable: false,
  },
  forbidden: {
    title: 'Key does not match this share',
    message: 'That management key does not manage this share.',
    retryable: false,
  },
}

const COPY_BY_STATUS: Record<number, ErrorCopy> = {
  401: { title: 'Access not allowed', message: 'This action needs valid access.', retryable: false },
  403: { title: 'Not allowed', message: 'This action is not available for your access.', retryable: false },
  404: { title: 'Not found', message: 'We could not find what you asked for.', retryable: false },
  409: {
    title: 'Something changed',
    message: 'The share changed while you were working. Refresh and try again.',
    retryable: true,
  },
  410: { title: 'No longer available', message: 'This is no longer available.', retryable: false },
  413: { title: 'Too large', message: 'The data is larger than the server accepts.', retryable: false },
  429: {
    title: 'Slow down',
    message: 'Too many requests were sent. Wait a moment before trying again.',
    retryable: true,
  },
}

const SERVER_ERROR_COPY: ErrorCopy = {
  title: 'Temporarily unavailable',
  message: 'Clyp is temporarily unavailable. Try again in a few minutes.',
  retryable: true,
}

const GENERIC_COPY: ErrorCopy = {
  title: 'Something went wrong',
  message: 'The request could not be completed. Try again.',
  retryable: true,
}

export function describeError(error: unknown): ErrorCopy {
  if (!(error instanceof ApiError)) {
    if (error instanceof Error && error.name === 'Error') {
      const message = error.message.trim()
      if (message && message.length <= 200) {
        return { title: 'Action needed', message, retryable: true }
      }
    }
    return GENERIC_COPY
  }
  const byCode = COPY_BY_CODE[error.code]
  if (byCode) return byCode
  if (error.status >= 500) return SERVER_ERROR_COPY
  return COPY_BY_STATUS[error.status] ?? GENERIC_COPY
}
