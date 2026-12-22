import type { ComponentProps, ReactNode } from 'react'
import { twMerge } from 'tailwind-merge'

const item =
  'relative inline-flex h-9 cursor-pointer items-center justify-center gap-2 px-3 text-sm font-medium transition-colors select-none pointer-coarse:h-11 [&_svg]:size-4'
const idle = 'text-gray-600 hover:bg-accent dark:text-gray-300'
// The underline marks the choice where the quiet fill alone is too faint.
const on =
  'bg-secondary text-secondary-foreground shadow-[inset_0_-2px_0_var(--color-ring)]'

/** Joined buttons (list/grid, theme, bulk actions): one hairline border, shared edges. */
export function SegmentedGroup({
  label,
  className,
  children,
}: {
  label: string
  className?: string
  children: ReactNode
}) {
  return (
    <div
      role="group"
      aria-label={label}
      className={twMerge(
        'inline-flex divide-x divide-gray-200 overflow-hidden rounded-[10px] border border-gray-200 dark:divide-gray-800 dark:border-gray-800',
        className,
      )}
    >
      {children}
    </div>
  )
}

/** A button in the group; active marks the chosen one (aria-pressed). */
export function Segment({
  active,
  className,
  ...props
}: ComponentProps<'button'> & { active?: boolean }) {
  return (
    <button
      type="button"
      aria-pressed={active}
      className={twMerge(
        item,
        active ? on : idle,
        'outline-none focus-visible:z-10 focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset disabled:pointer-events-none disabled:opacity-50',
        className,
      )}
      {...props}
    />
  )
}

/** A radio in the group (a real one, invisible and covering the whole segment). */
export function SegmentRadio({
  children,
  className,
  ...props
}: Omit<ComponentProps<'input'>, 'type' | 'children'> & {
  children: ReactNode
}) {
  return (
    <label
      className={twMerge(
        item,
        idle,
        'has-checked:bg-secondary has-checked:text-secondary-foreground has-checked:shadow-[inset_0_-2px_0_var(--color-ring)] has-focus-visible:z-10 has-focus-visible:ring-2 has-focus-visible:ring-ring has-focus-visible:ring-inset',
        className,
      )}
    >
      <input
        type="radio"
        className="absolute inset-0 size-full cursor-pointer opacity-0"
        {...props}
      />
      {children}
    </label>
  )
}
