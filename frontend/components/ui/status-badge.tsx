import type { ShareStatus } from '@/lib/api/types'
import { cn } from '@/lib/utils'

const STATUS: Record<ShareStatus, { label: string; className: string }> = {
  pending: { label: 'Waiting for first upload', className: 'bg-warning/10 text-warning border-warning/40' },
  active: { label: 'Active', className: 'bg-success/10 text-success border-success/40' },
  closed: { label: 'Closed to new content', className: 'bg-muted text-muted-foreground border-border' },
  revoked: { label: 'Revoked', className: 'bg-destructive/10 text-destructive border-destructive/40' },
  expired: { label: 'Expired', className: 'bg-destructive/10 text-destructive border-destructive/40' },
}

export function ShareStatusBadge({ status }: { status: ShareStatus }) {
  const copy = STATUS[status]
  return (
    <span
      className={cn(
        'inline-flex items-center gap-2 rounded-full border px-3 py-1 text-sm font-medium',
        copy.className,
      )}
    >
      <span aria-hidden className="size-2 rounded-full bg-current" />
      {copy.label}
    </span>
  )
}
