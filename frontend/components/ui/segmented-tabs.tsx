'use client'

import { useRef, type KeyboardEvent, type ReactNode } from 'react'
import { cn } from '@/lib/utils'

interface TabOption<T extends string> {
  value: T
  label: string
  icon: ReactNode
}

interface SegmentedTabsProps<T extends string> {
  label: string
  idPrefix: string
  options: readonly TabOption<T>[]
  value: T
  onChange: (value: T) => void
  className?: string
}

/** Icon-only tabs. The label is the accessible name and the tooltip. */
export function SegmentedTabs<T extends string>({ label, idPrefix, options, value, onChange, className }: SegmentedTabsProps<T>) {
  const buttons = useRef(new Map<T, HTMLButtonElement>())

  function handleKeyDown(event: KeyboardEvent<HTMLButtonElement>, index: number) {
    const step = event.key === 'ArrowRight' ? 1 : event.key === 'ArrowLeft' ? -1 : 0
    if (step === 0) return
    event.preventDefault()
    const next = options[(index + step + options.length) % options.length]
    onChange(next.value)
    buttons.current.get(next.value)?.focus()
  }

  return (
    <div role="tablist" aria-label={label}       className={cn('inline-flex items-center gap-1 rounded-full bg-background p-1 neu-pressed', className)}>
      {options.map((option, index) => {
        const selected = option.value === value
        return (
          <button
            key={option.value}
            ref={(node) => {
              if (node) buttons.current.set(option.value, node)
              else buttons.current.delete(option.value)
            }}
            type="button"
            role="tab"
            id={`${idPrefix}-${option.value}`}
            aria-label={option.label}
            title={option.label}
            aria-selected={selected}
            aria-controls={`${idPrefix}-panel-${option.value}`}
            tabIndex={selected ? 0 : -1}
            onClick={() => onChange(option.value)}
            onKeyDown={(event) => handleKeyDown(event, index)}
            className={cn(
              'grid size-11 place-items-center rounded-full transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring md:size-12',
              selected ? 'bg-primary text-primary-foreground neu-raised' : 'text-muted-foreground hover:text-foreground',
            )}
          >
            {option.icon}
          </button>
        )
      })}
    </div>
  )
}
