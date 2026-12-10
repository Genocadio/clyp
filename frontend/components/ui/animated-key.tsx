import { KeyRound } from 'lucide-react'
import { RadarRings } from '@/components/ui/radar'
import { cn } from '@/lib/utils'

/** Decorative animated key: rings radiate outward while the key bobs. */
export function AnimatedKey({ className }: { className?: string }) {
  return (
    <span aria-hidden className={cn('relative grid size-40 place-items-center md:size-56', className)}>
      <RadarRings />
      <span className="relative grid size-28 place-items-center rounded-full bg-primary text-primary-foreground shadow-xl shadow-primary/25 md:size-40">
        <KeyRound className="size-12 animate-key md:size-16" />
      </span>
    </span>
  )
}
