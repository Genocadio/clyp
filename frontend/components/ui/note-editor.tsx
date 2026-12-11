'use client'

import { useEffect, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import { ClipboardPaste, Eye, Pencil, WandSparkles, X } from 'lucide-react'
import { detectNoteKind, formatNoteContent } from '@/lib/note-format'
import { MAX_TEXT_BYTES } from '@/lib/validation'
import { NoteContentView } from './note-content-view'

const TYPING_IDLE_MS = 2000

const KIND_LABELS = {
  json: 'JSON',
  code: 'Code',
  markdown: 'Markdown',
  plain: null,
} as const

interface NoteEditorProps {
  id?: string
  ariaLabel?: string
  value: string
  onChange: (value: string) => void
  placeholder?: string
  className?: string
  readOnly?: boolean
  windowControls?: ReactNode
  bottomRightActions?: ReactNode
  onPasteBlocked?: () => void
}

export function NoteEditor({
  id,
  ariaLabel = 'Note',
  value,
  onChange,
  placeholder = 'Type or paste text, markdown, or code…',
  className = 'h-56 md:h-80',
  readOnly = false,
  windowControls,
  bottomRightActions,
  onPasteBlocked,
}: NoteEditorProps) {
  const lineNumbersRef = useRef<HTMLDivElement>(null)
  const textareaRef = useRef<HTMLTextAreaElement>(null)
  const [typing, setTyping] = useState(false)
  const [previewing, setPreviewing] = useState(readOnly)

  const kind = detectNoteKind(value)
  const kindLabel = KIND_LABELS[kind]
  const canFormat = !readOnly && (kind === 'json' || kind === 'code')
  const canPreview = value.trim().length > 0 && kind !== 'plain'

  useEffect(() => {
    setPreviewing(readOnly && kind !== 'plain')
  }, [readOnly, kind])

  useEffect(() => {
    if (!typing) return
    const timer = window.setTimeout(() => setTyping(false), TYPING_IDLE_MS)
    return () => window.clearTimeout(timer)
  }, [typing, value])

  useEffect(() => {
    if (!value.trim() && previewing) setPreviewing(false)
  }, [previewing, value])

  function handleClear() {
    onChange('')
    setTyping(false)
    setPreviewing(false)
    textareaRef.current?.focus()
  }

  function handleFormat() {
    const { formatted, changed } = formatNoteContent(value)
    if (changed) onChange(formatted)
  }

  async function handlePaste() {
    try {
      const clip = await navigator.clipboard.readText()
      if (!clip) return
      const combined = value && !value.endsWith('\n') ? `${value}\n${clip}` : `${value}${clip}`
      // Auto-format if pasting a standalone valid JSON blob into an empty editor.
      if (!value.trim() && detectNoteKind(clip) === 'json') {
        const { formatted } = formatNoteContent(clip)
        onChange(formatted)
      } else {
        onChange(combined)
      }
      setTyping(false)
    } catch {
      onPasteBlocked?.()
    }
  }

  function handleKeyDown(event: KeyboardEvent<HTMLTextAreaElement>) {
    const el = event.currentTarget
    if (event.key === 'Tab') {
      event.preventDefault()
      const start = el.selectionStart
      const end = el.selectionEnd
      const next = `${value.slice(0, start)}  ${value.slice(end)}`
      onChange(next)
      window.requestAnimationFrame(() => {
        el.selectionStart = el.selectionEnd = start + 2
      })
      return
    }
    if (event.key === 'Enter') {
      const start = el.selectionStart
      const end = el.selectionEnd
      const lineStart = value.lastIndexOf('\n', start - 1) + 1
      const currentLine = value.slice(lineStart, start)
      const baseIndent = currentLine.match(/^\s*/)?.[0] ?? ''
      const trimmedEnd = currentLine.trimEnd()
      const extraIndent = /[{[(:\]]$/.test(trimmedEnd) && !trimmedEnd.endsWith(']') ? '  ' : ''
      if (baseIndent || extraIndent) {
        event.preventDefault()
        const insert = `\n${baseIndent}${extraIndent}`
        const next = `${value.slice(0, start)}${insert}${value.slice(end)}`
        onChange(next)
        window.requestAnimationFrame(() => {
          el.selectionStart = el.selectionEnd = start + insert.length
        })
      }
    }
  }

  const lineNumbers = value.split('\n').map((_, index) => index + 1).join('\n')

  return (
    <div
      className={`relative flex min-h-0 w-full overflow-hidden rounded-3xl border border-input bg-surface focus-within:ring-2 focus-within:ring-ring ${className}`}
    >
      {windowControls ? (
        <div className="absolute top-2.5 left-2.5 z-20 flex items-center gap-1.5">
          {windowControls}
        </div>
      ) : null}

      {previewing ? (
        <div className={`min-h-0 w-full flex-1 overflow-y-auto p-4 pr-24 pb-14 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden ${windowControls ? 'pt-9' : ''}`}>
          <NoteContentView text={value} />
        </div>
      ) : (
        <>
          <div
            ref={lineNumbersRef}
            aria-hidden="true"
            className="w-10 shrink-0 select-none overflow-hidden border-r border-border/70 bg-muted/40 text-right font-mono text-sm leading-relaxed text-muted-foreground sm:text-base"
          >
            <pre className={`m-0 pr-2.5 pb-4 ${windowControls ? 'pt-9' : 'pt-4'}`}>{lineNumbers}</pre>
          </div>
          <textarea
            ref={textareaRef}
            id={id}
            aria-label={ariaLabel}
            value={value}
            readOnly={readOnly}
            onChange={(event) => {
              if (readOnly) return
              onChange(event.currentTarget.value)
              setTyping(true)
            }}
            onKeyDown={readOnly ? undefined : handleKeyDown}
            onScroll={(event) => {
              if (lineNumbersRef.current) lineNumbersRef.current.scrollTop = event.currentTarget.scrollTop
            }}
            placeholder={placeholder}
            maxLength={MAX_TEXT_BYTES}
            spellCheck={kind === 'plain' || kind === 'markdown'}
            autoCapitalize="off"
            autoCorrect="off"
            wrap={kind === 'code' || kind === 'json' ? 'off' : 'soft'}
            className={`min-h-0 min-w-0 w-full flex-1 resize-none overflow-auto bg-transparent px-4 pr-24 pb-14 font-mono text-sm leading-relaxed text-foreground outline-none sm:text-base [scrollbar-width:none] [&::-webkit-scrollbar]:hidden ${windowControls ? 'pt-9' : 'pt-4'}`}
          />
        </>
      )}

      {/* Top-right floating actions inside the typing box */}
      {value ? (
        <div className="absolute top-2.5 right-2.5 z-10 flex items-center gap-1.5">
          {canFormat && !previewing ? (
            <button
              type="button"
              onClick={handleFormat}
              aria-label="Format code"
              title="Auto-format"
              className="inline-flex size-9 items-center justify-center rounded-full bg-muted/90 text-foreground transition-colors hover:bg-input"
            >
              <WandSparkles className="size-4" aria-hidden />
            </button>
          ) : null}
          {canPreview ? (
            <button
              type="button"
              onClick={() => setPreviewing((current) => !current)}
              aria-label={previewing ? (readOnly ? 'View raw text' : 'Edit note') : 'Preview rendered note'}
              title={previewing ? (readOnly ? 'Raw text' : 'Edit') : 'Preview'}
              className={`inline-flex size-9 items-center justify-center rounded-full transition-colors ${
                previewing ? 'bg-primary text-primary-foreground' : 'bg-muted/90 text-foreground hover:bg-input'
              }`}
            >
              {previewing ? <Pencil className="size-4" aria-hidden /> : <Eye className="size-4" aria-hidden />}
            </button>
          ) : null}
          {!readOnly ? (
            <button
              type="button"
              onClick={handleClear}
              aria-label="Clear note"
              title="Clear note"
              className="inline-flex size-9 items-center justify-center rounded-full bg-muted/90 text-foreground transition-colors hover:bg-input"
            >
              <X className="size-4" aria-hidden />
            </button>
          ) : null}
        </div>
      ) : null}

      {/* Bottom-left auto-detected format pill */}
      {kindLabel ? (
        <span className="pointer-events-none absolute bottom-3 left-12 z-10 rounded-full bg-muted/85 px-2 py-0.5 text-[10px] font-semibold tracking-wide text-muted-foreground">
          {kindLabel}
        </span>
      ) : null}

      {/* Bottom-right floating actions inside the typing box */}
      {(!readOnly && !typing && !previewing) || bottomRightActions ? (
        <div className="absolute right-3 bottom-3 z-10 flex items-center gap-1.5">
          {!readOnly && !typing && !previewing ? (
            <button
              type="button"
              onClick={() => void handlePaste()}
              aria-label="Paste"
              title="Paste"
              className="inline-flex size-9 items-center justify-center rounded-full bg-muted/90 text-foreground transition-colors hover:bg-input animate-rise"
            >
              <ClipboardPaste className="size-4" aria-hidden />
            </button>
          ) : null}
          {bottomRightActions}
        </div>
      ) : null}
    </div>
  )
}
