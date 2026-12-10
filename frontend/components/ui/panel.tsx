import { useId, type ReactNode } from 'react'
import { cn } from '@/lib/utils'

interface PanelProps {
  title?: string
  description?: string
  children: ReactNode
  className?: string
}

export function Panel({ title, description, children, className }: PanelProps) {
  const titleId = useId()
  return (
    <section aria-labelledby={title ? titleId : undefined} className={cn('flex flex-col gap-4 rounded-3xl bg-background p-5 neu-raised', className)}>
      {title ? (
        <header className="flex flex-col gap-1">
          <h2 id={titleId} className="text-base font-semibold text-foreground">
            {title}
          </h2>
          {description ? <p className="text-sm text-muted-foreground">{description}</p> : null}
        </header>
      ) : null}
      {children}
    </section>
  )
}
