import { cn } from '@/lib/utils'

export function Skeleton({ className }: { className?: string }) {
  return <span aria-hidden className={cn('block animate-pulse rounded-xl bg-muted', className)} />
}

export function ItemListSkeleton({ rows = 3 }: { rows?: number }) {
  return (
    <div role="status" aria-label="Loading" aria-busy="true" className="flex flex-col gap-3">
      {Array.from({ length: rows }, (_, index) => (
        <div key={index} className="flex items-center gap-3 rounded-3xl bg-surface p-4">
          <Skeleton className="size-12 shrink-0 rounded-2xl" />
          <div className="flex min-w-0 flex-1 flex-col gap-2">
            <Skeleton className="h-4 w-2/5" />
            <Skeleton className="h-3 w-1/4" />
          </div>
          <Skeleton className="size-11 shrink-0 rounded-full" />
        </div>
      ))}
    </div>
  )
}

export function ManageSkeleton() {
  return (
    <div aria-busy="true" className="flex flex-col gap-6">
      <section aria-hidden className="flex flex-col gap-4 rounded-3xl bg-surface p-5">
        <Skeleton className="h-5 w-40" />
        <Skeleton className="h-7 w-24 rounded-full" />
        <div className="grid grid-cols-2 gap-4">
          {Array.from({ length: 4 }, (_, index) => (
            <div key={index} className="flex flex-col gap-2">
              <Skeleton className="h-3 w-16" />
              <Skeleton className="h-5 w-24" />
            </div>
          ))}
        </div>
      </section>
      <section aria-hidden className="flex flex-col gap-4 rounded-3xl bg-surface p-5">
        <Skeleton className="h-5 w-28" />
        <ItemListSkeleton rows={2} />
      </section>
    </div>
  )
}

export function BootSkeleton() {
  return (
    <div
      role="status"
      aria-label="Loading Clyp"
      aria-busy="true"
      className="mx-auto flex w-full max-w-md flex-1 flex-col items-center justify-center gap-6 px-4 md:max-w-5xl md:px-8"
    >
      <Skeleton className="size-40 rounded-full" />
      <Skeleton className="h-4 w-40" />
      <Skeleton className="h-12 w-full max-w-xs rounded-full" />
    </div>
  )
}
