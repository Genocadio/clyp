'use client'

import { RefreshCw } from 'lucide-react'
import { TextField } from '@/components/ui/field'
import { Sheet } from '@/components/ui/sheet'
import { Switch } from '@/components/ui/switch'
import { cn } from '@/lib/utils'
import { LIFETIME_OPTIONS } from '@/lib/validation'

const PIN_LENGTH = 6

function generatePin(): string {
  const values = crypto.getRandomValues(new Uint32Array(PIN_LENGTH))
  return Array.from(values, (value) => String(value % 10)).join('')
}

interface ShareOptionsSheetProps {
  open: boolean
  onClose: () => void
  lifetimeSeconds: number
  onLifetimeChange: (seconds: number) => void
  usePin: boolean
  onUsePinChange: (usePin: boolean) => void
  pin: string
  onPinChange: (pin: string) => void
  pinError?: string
  saveError?: string | null
  saving?: boolean
}

export function ShareOptionsSheet({
  open,
  onClose,
  lifetimeSeconds,
  onLifetimeChange,
  usePin,
  onUsePinChange,
  pin,
  onPinChange,
  pinError,
  saveError,
  saving = false,
}: ShareOptionsSheetProps) {
  function handleUsePinChange(next: boolean) {
    onUsePinChange(next)
    if (next && !pin) onPinChange(generatePin())
  }

  return (
    <Sheet open={open} onClose={onClose} title="Options">
      <div className="flex flex-col gap-5">
        <div role="radiogroup" aria-label="Lasts" className="grid grid-cols-3 gap-2">
          {LIFETIME_OPTIONS.map((option) => {
            const selected = option.seconds === lifetimeSeconds
            return (
              <button
                key={option.seconds}
                type="button"
                role="radio"
                aria-checked={selected}
                onClick={() => onLifetimeChange(option.seconds)}
                className={cn(
                  'h-12 rounded-2xl bg-background text-sm font-semibold transition-colors',
                  selected ? 'neu-pressed text-primary' : 'neu-raised text-foreground',
                )}
              >
                {option.label}
              </button>
            )
          })}
        </div>

        <div className="flex flex-col gap-4 rounded-2xl bg-background p-4 neu-pressed">
          <Switch label="PIN" checked={usePin} onChange={handleUsePinChange} />
          {usePin ? (
            <div className="flex items-end gap-2">
              <div className="min-w-0 flex-1">
                <TextField
                  id="compose-pin"
                  label="PIN"
                  inputMode="numeric"
                  autoComplete="off"
                  maxLength={8}
                  value={pin}
                  onChange={(event) => onPinChange(event.currentTarget.value.replace(/\D/g, ''))}
                  error={pinError}
                />
              </div>
              <button
                type="button"
                onClick={() => onPinChange(generatePin())}
                aria-label="New PIN"
                title="New PIN"
                className="inline-flex size-11 shrink-0 items-center justify-center rounded-full bg-background text-foreground neu-raised transition-colors active:neu-pressed"
              >
                <RefreshCw className="size-4" aria-hidden />
              </button>
            </div>
          ) : null}
          {saving ? <p role="status" className="text-sm text-muted-foreground">Saving PIN…</p> : null}
          {saveError ? <p role="alert" className="text-sm text-destructive">{saveError}</p> : null}
        </div>
      </div>
    </Sheet>
  )
}
