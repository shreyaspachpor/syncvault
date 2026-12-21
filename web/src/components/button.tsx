// shadcn/ui Button. Main action: a darker fill rolls up on hover (liquid roll). Delete: a slanted wipe.
import { cva, type VariantProps } from 'class-variance-authority'
import { clsx } from 'clsx'
import type { ComponentProps } from 'react'
import { twMerge } from 'tailwind-merge'
import { Spinner } from './feedback'

// The fill sits behind the label (-z-10 inside the button's own stacking context).
const fill =
  'before:pointer-events-none before:absolute before:-z-10 before:transition-transform before:duration-300 before:ease-out'

const buttonVariants = cva(
  "relative isolate inline-flex shrink-0 cursor-pointer items-center justify-center gap-2 overflow-hidden rounded-lg text-sm font-medium whitespace-nowrap transition-[color,background-color,border-color,transform] duration-200 outline-none select-none focus-visible:ring-[3px] focus-visible:ring-ring/60 active:translate-y-px disabled:pointer-events-none disabled:opacity-50 aria-invalid:ring-destructive/30 [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4",
  {
    variants: {
      variant: {
        default: `bg-primary text-primary-foreground ${fill} before:inset-x-[-25%] before:-top-1/2 before:h-[200%] before:translate-y-3/4 before:rounded-[50%] before:bg-blue-800 hover:before:translate-y-0`,
        destructive: `bg-destructive text-white ${fill} before:inset-0 before:origin-top-left before:-translate-x-full before:rotate-[10deg] before:bg-red-700 hover:before:translate-x-0 hover:before:rotate-0 focus-visible:ring-destructive/30`,
        outline:
          'border border-input bg-transparent hover:bg-accent hover:text-accent-foreground',
        secondary:
          'bg-secondary text-secondary-foreground hover:bg-secondary/70',
        ghost: 'hover:bg-accent hover:text-accent-foreground',
        link: 'text-blue-700 underline-offset-4 hover:underline dark:text-blue-300',
      },
      size: {
        default: 'h-9 px-4 pointer-coarse:h-11',
        xs: "h-6 gap-1 rounded-md px-2 text-xs pointer-coarse:h-9 [&_svg:not([class*='size-'])]:size-3",
        sm: 'h-8 gap-1.5 px-3 pointer-coarse:h-10',
        lg: 'h-11 px-6',
        icon: 'size-9 pointer-coarse:size-11',
        'icon-xs':
          "size-6 rounded-md pointer-coarse:size-9 [&_svg:not([class*='size-'])]:size-3",
        'icon-sm': 'size-8 pointer-coarse:size-10',
        'icon-lg': 'size-11',
      },
    },
    defaultVariants: { variant: 'default', size: 'default' },
  },
)

/** pending: disables the button and shows a spinner over the label, so the width stays the same. */
function Button({
  className,
  variant = 'default',
  size = 'default',
  pending,
  disabled,
  children,
  ...props
}: ComponentProps<'button'> &
  VariantProps<typeof buttonVariants> & { pending?: boolean }) {
  return (
    <button
      data-slot="button"
      data-variant={variant}
      data-size={size}
      aria-busy={pending || undefined}
      disabled={disabled || pending}
      className={twMerge(clsx(buttonVariants({ variant, size, className })))}
      {...props}
    >
      {pending && (
        <Spinner className="absolute top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2" />
      )}
      {pending ? (
        <span className="inline-flex items-center gap-2 opacity-0">
          {children}
        </span>
      ) : (
        children
      )}
    </button>
  )
}

// eslint-disable-next-line react-refresh/only-export-components -- shadcn/ui keeps the variants beside the component
export { Button, buttonVariants }
