import type { ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { describeError } from '@/lib/errors/describe-error'
import { Button } from '@/components/ui/button'

type Tone = 'info' | 'success' | 'warning' | 'danger'

const toneClass: Record<Tone, string> = {
  info: 'border-border bg-surface',
  success: 'border-success/40 bg-success/10',
  warning: 'border-warning/40 bg-warning/10',
  danger: 'border-destructive/40 bg-destructive/10',
}

interface AlertProps {
  tone?: Tone
  title?: ReactNode
  children?: ReactNode
  /** Use "alert" only for errors that interrupt the task; "status" for updates. */
  role?: 'alert' | 'status' | 'note'
  className?: string
}

export function Alert({ tone = 'info', title, children, role = 'note', className }: AlertProps) {
  return (
    <div
      role={role === 'note' ? undefined : role}
      className={cn('rounded-xl border p-4 text-sm leading-relaxed', toneClass[tone], className)}
    >
      {title ? <p className="font-semibold text-foreground">{title}</p> : null}
      {children ? <div className={cn(title ? 'mt-1' : undefined, 'text-foreground')}>{children}</div> : null}
    </div>
  )
}

interface ErrorAlertProps {
  error: unknown
  onRetry?: () => void
  className?: string
}

export function ErrorAlert({ error, onRetry, className }: ErrorAlertProps) {
  const copy = describeError(error)
  return (
    <Alert tone="danger" role="alert" title={copy.title} className={className}>
      <p>{copy.message}</p>
      {onRetry && copy.retryable ? (
        <Button variant="outline" size="lg" className="mt-3 h-11 px-4" onClick={onRetry}>
          Try again
        </Button>
      ) : null}
    </Alert>
  )
}
