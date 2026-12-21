import { twMerge } from 'tailwind-merge'

/** A grey block that stands in for content while it loads; give it the size of what will replace it. */
export function Skeleton({ className }: { className?: string }) {
  return (
    <div
      aria-hidden="true"
      className={twMerge(
        'animate-pulse rounded-md bg-gray-200 dark:bg-gray-800',
        className,
      )}
    />
  )
}
