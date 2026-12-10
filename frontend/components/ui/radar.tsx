import type { ReactNode } from 'react'
import { cn } from '@/lib/utils'

/** Expanding rings that signal the app is listening. Decorative only. */
export function RadarRings({ className }: { className?: string }) {
  return (
    <div aria-hidden className={cn('pointer-events-none absolute inset-0', className)}>
      {[0, 1, 2].map((ring) => (
        <span
          key={ring}
          className="absolute inset-0 rounded-full border border-primary/50 animate-radar"
          style={{ animationDelay: `${ring * 0.9}s` }}
        />
      ))}
    </div>
  )
}

export function Radar({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <div className={cn('relative grid size-36 place-items-center', className)}>
      <RadarRings />
      <div className="relative grid size-20 place-items-center rounded-full bg-primary text-primary-foreground shadow-lg shadow-primary/25 animate-pop">
        {children}
      </div>
    </div>
  )
}
