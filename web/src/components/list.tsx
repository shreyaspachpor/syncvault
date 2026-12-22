import type { ComponentProps } from 'react'
import { twMerge } from 'tailwind-merge'

/** The open, hairline-divided list used by Shared, Trash and Devices. */
export function List({ className, ...props }: ComponentProps<'ul'>) {
  return (
    <ul
      className={twMerge(
        'divide-y divide-gray-200 border-y border-gray-200 dark:divide-gray-800 dark:border-gray-800',
        className,
      )}
      {...props}
    />
  )
}

/** A pulsing placeholder; give it the size of what it stands in for so nothing jumps. */
export function Skeleton({ className }: { className?: string }) {
  return (
    <div
      aria-hidden="true"
      className={twMerge('animate-pulse rounded-md bg-mist', className)}
    />
  )
}

/** Skeleton rows for a List while its data loads. */
export function ListSkeleton({ rows = 3 }: { rows?: number }) {
  return (
    <List aria-busy="true" aria-label="Loading">
      {Array.from({ length: rows }, (_, i) => (
        <li key={i} className="flex items-center gap-3 px-4 py-3.5">
          <Skeleton className="size-10 rounded-[3px] [clip-path:polygon(0_0,70%_0,100%_30%,100%_100%,0_100%)]" />
          <div className="flex flex-1 flex-col gap-2">
            <Skeleton className="h-4 w-40" />
            <Skeleton className="h-3.5 w-56 max-w-full" />
          </div>
        </li>
      ))}
    </List>
  )
}
