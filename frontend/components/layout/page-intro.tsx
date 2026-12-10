import type { ReactNode } from 'react'

export function PageIntro({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <header className="flex flex-col gap-1.5 pb-6">
      <h1 className="text-2xl font-semibold tracking-tight text-balance text-foreground">{title}</h1>
      {children ? <div className="text-sm leading-relaxed text-muted-foreground">{children}</div> : null}
    </header>
  )
}
