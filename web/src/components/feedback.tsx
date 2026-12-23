import { Loader2, type LucideIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import { twMerge } from 'tailwind-merge'

export function Spinner({ className }: { className?: string }) {
  return (
    <Loader2
      aria-hidden="true"
      className={twMerge('size-4 animate-spin', className)}
    />
  )
}

/** A tick that draws itself; put it in a Button (or beside a status line) once something is saved. */
export function SuccessTick({ className }: { className?: string }) {
  return (
    <svg
      aria-hidden="true"
      viewBox="0 0 16 16"
      className={twMerge('size-4', className)}
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path
        d="M3 8.5l3.2 3.2L13 4.5"
        pathLength={1}
        strokeDasharray={1}
        style={{ animation: 'sv-draw 320ms ease-out both' }}
      />
    </svg>
  )
}

/** A bar for progress; pass the same label a screen reader should hear. */
export function Progress({
  value,
  max = 100,
  label,
  className,
}: {
  value: number
  max?: number
  label: string
  className?: string
}) {
  const pct = max > 0 ? Math.min(100, (value / max) * 100) : 0
  return (
    <div
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={max}
      aria-valuenow={Math.min(value, max)}
      className={twMerge(
        'h-1.5 w-full overflow-hidden rounded-full bg-gray-200 dark:bg-gray-800',
        className,
      )}
    >
      <div
        className="h-full rounded-full bg-primary transition-[width] duration-300 dark:bg-blue-400"
        style={{ width: `${pct}%` }}
      />
    </div>
  )
}

/** Progress as a row of small squares in the current text colour (give it a width to make it a board). */
export function Blocks({
  value,
  max = 100,
  label,
  count = 24,
  className,
}: {
  value: number
  max?: number
  label: string
  count?: number
  className?: string
}) {
  // Anything above zero shows, and only a finished value fills the last block.
  const part = Math.floor((value / max) * count)
  const filled =
    value <= 0
      ? 0
      : value >= max
        ? count
        : Math.max(1, Math.min(count - 1, part))
  return (
    <div
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={max}
      aria-valuenow={Math.min(value, max)}
      className={twMerge('flex flex-wrap gap-0.5', className)}
    >
      {Array.from({ length: count }, (_, i) => (
        <span
          key={i}
          className={`size-3 bg-current ${i < filled ? '[animation:sv-block_160ms_ease-out]' : 'opacity-20'}`}
        />
      ))}
    </div>
  )
}

/** A small label such as a role. tone="accent" for the one that matters (pine). */
export function Badge({
  tone = 'neutral',
  children,
  className,
}: {
  tone?: 'neutral' | 'accent'
  children: ReactNode
  className?: string
}) {
  return (
    <span
      className={twMerge(
        'inline-flex items-center gap-1 rounded-md bg-mist px-1.5 py-0.5 text-xs font-medium',
        tone === 'accent'
          ? 'text-primary dark:text-blue-300'
          : 'text-gray-700 dark:text-gray-200',
        className,
      )}
    >
      {children}
    </span>
  )
}

/** Page title (an h1), an optional line under it, and actions on the right (they wrap under it on a phone). */
export function PageHeader({
  title,
  description,
  actions,
}: {
  title: string
  description?: ReactNode
  actions?: ReactNode
}) {
  return (
    <header className="mb-6 flex flex-wrap items-end justify-between gap-x-4 gap-y-3">
      <div className="min-w-0">
        <h1 className="font-display text-[28px] leading-9 font-semibold tracking-tight">
          {title}
        </h1>
        {description && (
          <p className="mt-1 text-sm text-gray-500">{description}</p>
        )}
      </div>
      {actions && <div className="flex flex-wrap gap-2">{actions}</div>}
    </header>
  )
}

/** An icon, one plain sentence and (optionally) one action. */
export function EmptyState({
  icon: Icon,
  children,
  action,
}: {
  icon: LucideIcon
  children: ReactNode
  action?: ReactNode
}) {
  return (
    <div className="flex flex-col items-center gap-3 px-4 py-16 text-center">
      <span className="grid size-12 place-items-center bg-mist text-gray-600 [clip-path:polygon(0_0,70%_0,100%_30%,100%_100%,0_100%)] dark:text-gray-300">
        <Icon aria-hidden="true" className="size-6" strokeWidth={1.5} />
      </span>
      <p className="max-w-sm text-sm text-gray-500">{children}</p>
      {action}
    </div>
  )
}
