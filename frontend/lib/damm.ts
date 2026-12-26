/**
 * Damm check digit for access and room codes: six random digits plus one
 * check digit. It catches every single mistyped digit and every swap of two
 * neighbouring digits, so a typo is reported here instead of being sent as a
 * guess. Matches backend/internal/damm.
 */
const TABLE = [
  [0, 3, 1, 7, 5, 9, 8, 6, 4, 2],
  [7, 0, 9, 2, 1, 5, 4, 8, 6, 3],
  [4, 2, 0, 6, 8, 7, 1, 3, 5, 9],
  [1, 7, 5, 0, 9, 8, 3, 4, 2, 6],
  [6, 1, 2, 3, 0, 4, 5, 9, 7, 8],
  [3, 6, 7, 4, 2, 0, 9, 5, 8, 1],
  [5, 8, 6, 9, 7, 2, 0, 1, 3, 4],
  [8, 9, 4, 5, 3, 6, 2, 0, 1, 7],
  [9, 4, 3, 8, 6, 1, 7, 2, 0, 5],
  [2, 5, 8, 1, 4, 3, 6, 7, 9, 0],
]

/** Codes now have 7 digits; codes issued before the check digit have 6. */
export const CODE_LENGTH = 7
export const LEGACY_CODE_LENGTH = 6

function interim(digits: string): number | null {
  if (!/^\d+$/.test(digits)) return null
  let state = 0
  for (const digit of digits) state = TABLE[state][digit.charCodeAt(0) - 48]
  return state
}

export function checkDigit(digits: string): string | null {
  const state = interim(digits)
  return state === null ? null : String(state)
}

export function dammValid(code: string): boolean {
  return interim(code) === 0
}

export type CodeCheck = 'valid' | 'legacy' | 'incomplete' | 'typo'

/** Classifies what the user typed, before anything is sent. */
export function checkAccessCode(value: string): CodeCheck {
  const code = value.trim()
  if (!/^\d*$/.test(code)) return 'typo'
  if (code.length === CODE_LENGTH) return dammValid(code) ? 'valid' : 'typo'
  if (code.length === LEGACY_CODE_LENGTH) return 'legacy'
  return 'incomplete'
}

/** Groups a code for reading aloud: "123 4567", or "123 456" for an old code. */
export function formatAccessCode(code: string): string {
  return /^\d+$/.test(code) && (code.length === CODE_LENGTH || code.length === LEGACY_CODE_LENGTH) ? `${code.slice(0, 3)} ${code.slice(3)}` : code
}
