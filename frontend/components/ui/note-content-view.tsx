'use client'

import type { ReactNode } from 'react'
import { detectNoteKind } from '@/lib/note-format'

function renderInlineMarkdown(text: string): ReactNode[] {
  const tokens: ReactNode[] = []
  const regex = /(\*\*[^*]+\*\*|`[^`]+`|\*[^*]+\*|\[[^\]]+\]\(https?:\/\/[^\s)]+\))/g
  let lastIndex = 0
  let match: RegExpExecArray | null
  let key = 0

  while ((match = regex.exec(text)) !== null) {
    if (match.index > lastIndex) {
      tokens.push(text.slice(lastIndex, match.index))
    }
    const token = match[0]
    if (token.startsWith('**') && token.endsWith('**')) {
      tokens.push(<strong key={key++} className="font-semibold text-foreground">{token.slice(2, -2)}</strong>)
    } else if (token.startsWith('`') && token.endsWith('`')) {
      tokens.push(
        <code key={key++} className="rounded bg-muted px-1 py-0.5 font-mono text-[0.85em] text-foreground">
          {token.slice(1, -1)}
        </code>,
      )
    } else if (token.startsWith('*') && token.endsWith('*')) {
      tokens.push(<em key={key++} className="italic">{token.slice(1, -1)}</em>)
    } else if (token.startsWith('[')) {
      const linkMatch = /^\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)$/.exec(token)
      if (linkMatch) {
        tokens.push(
          <a
            key={key++}
            href={linkMatch[2]}
            target="_blank"
            rel="noopener noreferrer"
            className="text-primary underline underline-offset-2 hover:opacity-80"
          >
            {linkMatch[1]}
          </a>,
        )
      } else {
        tokens.push(token)
      }
    }
    lastIndex = regex.lastIndex
  }

  if (lastIndex < text.length) {
    tokens.push(text.slice(lastIndex))
  }
  return tokens
}

function renderMarkdownBlocks(text: string): ReactNode[] {
  const lines = text.replace(/\r\n?/g, '\n').split('\n')
  const blocks: ReactNode[] = []
  let i = 0
  let key = 0

  while (i < lines.length) {
    const line = lines[i]

    // Fenced code block
    if (line.trimStart().startsWith('```')) {
      const lang = line.trimStart().slice(3).trim()
      const codeLines: string[] = []
      i++
      while (i < lines.length && !lines[i].trimStart().startsWith('```')) {
        codeLines.push(lines[i])
        i++
      }
      if (i < lines.length) i++
      blocks.push(
        <pre
          key={key++}
          className="overflow-x-auto rounded-xl bg-muted/80 p-3 font-mono text-xs leading-relaxed text-foreground"
        >
          {lang ? <div className="mb-1 text-[10px] uppercase tracking-wider text-muted-foreground">{lang}</div> : null}
          <code>{codeLines.join('\n')}</code>
        </pre>,
      )
      continue
    }

    // Blank line
    if (!line.trim()) {
      i++
      continue
    }

    // Heading
    const heading = /^(#{1,6})\s+(.+)$/.exec(line)
    if (heading) {
      const level = heading[1].length
      const cls =
        level === 1
          ? 'text-lg font-semibold text-foreground'
          : level === 2
            ? 'text-base font-semibold text-foreground'
            : 'text-sm font-semibold text-foreground'
      blocks.push(
        <p key={key++} className={cls}>
          {renderInlineMarkdown(heading[2])}
        </p>,
      )
      i++
      continue
    }

    // Blockquote
    if (line.trimStart().startsWith('> ')) {
      const quoteLines: string[] = []
      while (i < lines.length && lines[i].trimStart().startsWith('> ')) {
        quoteLines.push(lines[i].trimStart().slice(2))
        i++
      }
      blocks.push(
        <blockquote
          key={key++}
          className="border-l-2 border-primary/50 pl-3 text-sm italic text-muted-foreground"
        >
          {renderInlineMarkdown(quoteLines.join(' '))}
        </blockquote>,
      )
      continue
    }

    // Unordered list
    if (/^\s*[-*+]\s+/.test(line)) {
      const items: string[] = []
      while (i < lines.length && /^\s*[-*+]\s+/.test(lines[i])) {
        items.push(lines[i].replace(/^\s*[-*+]\s+/, ''))
        i++
      }
      blocks.push(
        <ul key={key++} className="list-disc space-y-1 pl-5 text-sm text-foreground">
          {items.map((item, idx) => (
            <li key={idx}>{renderInlineMarkdown(item)}</li>
          ))}
        </ul>,
      )
      continue
    }

    // Ordered list
    if (/^\s*\d+\.\s+/.test(line)) {
      const items: string[] = []
      while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i])) {
        items.push(lines[i].replace(/^\s*\d+\.\s+/, ''))
        i++
      }
      blocks.push(
        <ol key={key++} className="list-decimal space-y-1 pl-5 text-sm text-foreground">
          {items.map((item, idx) => (
            <li key={idx}>{renderInlineMarkdown(item)}</li>
          ))}
        </ol>,
      )
      continue
    }

    // Paragraph
    const paraLines: string[] = []
    while (
      i < lines.length &&
      lines[i].trim() &&
      !lines[i].trimStart().startsWith('```') &&
      !/^#{1,6}\s+/.test(lines[i]) &&
      !lines[i].trimStart().startsWith('> ') &&
      !/^\s*[-*+]\s+/.test(lines[i]) &&
      !/^\s*\d+\.\s+/.test(lines[i])
    ) {
      paraLines.push(lines[i])
      i++
    }
    blocks.push(
      <p key={key++} className="text-sm leading-relaxed text-foreground whitespace-pre-wrap break-words">
        {renderInlineMarkdown(paraLines.join('\n'))}
      </p>,
    )
  }

  return blocks
}

export function NoteContentView({ text, className = '' }: { text: string; className?: string }) {
  const kind = detectNoteKind(text)

  if (kind === 'markdown') {
    return <div className={`space-y-2 ${className}`}>{renderMarkdownBlocks(text)}</div>
  }

  if (kind === 'json' || kind === 'code') {
    const lines = text.replace(/\r\n?/g, '\n').split('\n')
    return (
      <div className={`flex overflow-auto rounded-xl bg-muted/70 font-mono text-xs leading-relaxed text-foreground ${className}`}>
        <pre aria-hidden="true" className="select-none border-r border-border/60 px-2.5 py-2 text-right text-muted-foreground">
          {lines.map((_, idx) => idx + 1).join('\n')}
        </pre>
        <pre className="flex-1 overflow-x-auto px-3 py-2">
          <code>{text}</code>
        </pre>
      </div>
    )
  }

  return (
    <pre className={`font-sans text-sm leading-relaxed whitespace-pre-wrap break-words text-foreground ${className}`}>
      {text}
    </pre>
  )
}
