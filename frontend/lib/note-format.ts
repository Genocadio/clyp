export type NoteKind = 'json' | 'code' | 'markdown' | 'plain'

const MARKDOWN_PATTERNS = [
  /^#{1,6}\s+\S/m,
  /^```/m,
  /^\s*[-*+]\s+\S/m,
  /^\s*\d+\.\s+\S/m,
  /^\s*>\s+\S/m,
  /\*\*[^*\n]+\*\*/,
  /\[[^\]\n]+\]\(https?:\/\/[^\s)]+\)/,
]

const CODE_PATTERNS = [
  /\b(function|const|let|var|import|export|return|async|await|interface|type)\b/,
  /\b(package|func|struct|defer|chan|go)\b/,
  /\b(def|class|elif|lambda|from)\b/,
  /\b(SELECT|INSERT|UPDATE|DELETE|CREATE TABLE)\b/i,
  /=>|\{\s*\n|\n\s*\}|<\/[a-zA-Z][\w-]*>/,
]

export function detectNoteKind(text: string): NoteKind {
  const trimmed = text.trim()
  if (!trimmed) return 'plain'

  if ((trimmed.startsWith('{') && trimmed.endsWith('}')) || (trimmed.startsWith('[') && trimmed.endsWith(']'))) {
    try {
      JSON.parse(trimmed)
      return 'json'
    } catch {
      // Not valid JSON; continue checking code/markdown.
    }
  }

  if (MARKDOWN_PATTERNS.some((pattern) => pattern.test(trimmed))) {
    return 'markdown'
  }

  let codeHits = 0
  for (const pattern of CODE_PATTERNS) {
    if (pattern.test(trimmed)) codeHits++
  }
  if (codeHits >= 2 || (codeHits >= 1 && trimmed.includes('\n'))) {
    return 'code'
  }

  return 'plain'
}

export function formatNoteContent(text: string): { formatted: string; changed: boolean } {
  const normalized = text.replace(/\r\n?/g, '\n')
  const trimmed = normalized.trim()
  if (!trimmed) return { formatted: normalized, changed: false }

  // 1. Pretty-print valid JSON.
  if ((trimmed.startsWith('{') && trimmed.endsWith('}')) || (trimmed.startsWith('[') && trimmed.endsWith(']'))) {
    try {
      const pretty = JSON.stringify(JSON.parse(trimmed), null, 2)
      return { formatted: pretty, changed: pretty !== text }
    } catch {
      // Fall through to generic code formatting.
    }
  }

  // 2. Indent brace-delimited code and clean trailing spaces/tabs.
  const lines = normalized.split('\n')
  let depth = 0
  const output: string[] = []
  const hasBraces = /[{}]/.test(normalized)

  for (const rawLine of lines) {
    const clean = rawLine.replace(/\t/g, '  ').trimEnd()
    if (!hasBraces) {
      output.push(clean)
      continue
    }
    const content = clean.trimStart()
    if (!content) {
      output.push('')
      continue
    }
    const leadingClosers = content.match(/^[}\])]+/)?.[0].length ?? 0
    depth = Math.max(0, depth - leadingClosers)
    output.push(`${'  '.repeat(depth)}${content}`)

    // Count net brace delta ignoring strings roughly.
    let delta = 0
    for (const ch of content) {
      if (ch === '{' || ch === '[') delta++
      else if (ch === '}' || ch === ']') delta--
    }
    depth = Math.max(0, depth + delta + leadingClosers)
  }

  const formatted = output.join('\n')
  return { formatted, changed: formatted !== text }
}
