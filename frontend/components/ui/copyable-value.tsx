'use client'

import { useId, useRef, useState, type ReactNode } from 'react'
import { Check, Copy } from 'lucide-react'
import { cn } from '@/lib/utils'
import { formatAccessCode } from '@/lib/damm'

interface CopyableValueProps {
  label: string
  value: string
  copyLabel?: string
  mono?: boolean
  large?: boolean
  hint?: ReactNode
}

function selectText(node: HTMLElement | null) {
  if (!node) return
  const range = document.createRange()
  range.selectNodeContents(node)
  const selection = window.getSelection()
  selection?.removeAllRanges()
  selection?.addRange(range)
}

export function CopyableValue({ label, value, copyLabel = 'Copy', mono = true, large = false, hint }: CopyableValueProps) {
  const labelId = useId()
  const valueRef = useRef<HTMLElement>(null)
  const [status, setStatus] = useState<'idle' | 'copied' | 'blocked'>('idle')

  async function copy() {
    try {
      await navigator.clipboard.writeText(value)
      setStatus('copied')
      window.setTimeout(() => setStatus('idle'), 1800)
    } catch {
      selectText(valueRef.current)
      setStatus('blocked')
    }
  }

  const shown = large ? formatAccessCode(value) : value

  return (
    <div className="flex flex-col gap-2">
      <span id={labelId} className="text-sm text-muted-foreground">
        {label}
      </span>
      <div className="flex items-center gap-3 rounded-2xl bg-muted py-3 pr-2 pl-4">
        <code
          ref={valueRef}
          aria-labelledby={labelId}
          className={cn(
            'min-w-0 flex-1 break-all text-foreground',
            mono && 'font-mono',
            large ? 'text-3xl font-semibold tracking-wider' : 'text-sm',
          )}
        >
          {shown}
        </code>
        <button
          type="button"
          onClick={copy}
          aria-label={copyLabel}
          className="inline-flex size-11 shrink-0 items-center justify-center rounded-full bg-surface text-foreground transition-colors hover:bg-border"
        >
          {status === 'copied' ? <Check className="size-5 text-success" aria-hidden /> : <Copy className="size-5" aria-hidden />}
        </button>
      </div>
      <p role="status" aria-live="polite" className="sr-only">
        {status === 'copied' ? 'Copied' : status === 'blocked' ? 'Copy blocked. The text is selected.' : ''}
      </p>
      {hint ? <p className="text-sm text-muted-foreground">{hint}</p> : null}
    </div>
  )
}
