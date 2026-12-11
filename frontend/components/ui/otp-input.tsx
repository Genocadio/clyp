'use client'

import { useRef, type ChangeEvent, type KeyboardEvent } from 'react'

interface OtpInputProps {
  label: string
  value: string
  onChange: (value: string) => void
  length?: number
  invalid?: boolean
  disabled?: boolean
}

export function OtpInput({ label, value, onChange, length = 6, invalid, disabled }: OtpInputProps) {
  const inputs = useRef<(HTMLInputElement | null)[]>([])

  function focusAt(index: number) {
    inputs.current[Math.min(Math.max(index, 0), length - 1)]?.focus()
  }

  function handleChange(index: number, event: ChangeEvent<HTMLInputElement>) {
    const raw = event.currentTarget.value.replace(/\D/g, '')
    const previous = value.charAt(index)
    const typed = previous && raw.length > 1 && raw.startsWith(previous) ? raw.slice(1) : raw

    if (typed.length === 0) {
      onChange((value.slice(0, index) + value.slice(index + 1)).slice(0, length))
      return
    }
    onChange((value.slice(0, index) + typed + value.slice(index + typed.length)).slice(0, length))
    focusAt(index + typed.length)
  }

  function handleKeyDown(index: number, event: KeyboardEvent<HTMLInputElement>) {
    if (event.key === 'Backspace' && !value.charAt(index) && index > 0) {
      event.preventDefault()
      onChange(value.slice(0, index - 1) + value.slice(index))
      focusAt(index - 1)
    }
  }

  return (
    <div role="group" aria-label={label} className="flex justify-center gap-0.5 md:gap-2">
      {Array.from({ length }, (_, index) => (
        <input
          key={index}
          ref={(node) => {
            inputs.current[index] = node
          }}
          aria-label={`${label}, digit ${index + 1} of ${length}`}
          inputMode="numeric"
          autoComplete={index === 0 ? 'one-time-code' : 'off'}
          value={value.charAt(index)}
          disabled={disabled}
          aria-invalid={invalid || undefined}
          onChange={(event) => handleChange(index, event)}
          onKeyDown={(event) => handleKeyDown(index, event)}
          onFocus={(event) => event.currentTarget.select()}
          className="size-10 rounded-lg border border-input bg-background text-center font-mono text-lg font-semibold text-foreground outline-none neu-pressed transition-colors focus:border-primary focus:ring-2 focus:ring-ring aria-invalid:border-destructive disabled:opacity-60 md:size-12 md:rounded-2xl md:text-2xl"
        />
      ))}
    </div>
  )
}
