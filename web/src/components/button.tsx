// shadcn/ui Button, flat: hover changes the colour, a press moves it 1px.
import { cva, type VariantProps } from 'class-variance-authority'
import { clsx } from 'clsx'
import type { ComponentProps } from 'react'
import { twMerge } from 'tailwind-merge'
import { Spinner } from './feedback'

const buttonVariants = cva(
  "relative inline-flex shrink-0 cursor-pointer items-center justify-center gap-2 rounded-[10px] text-sm font-medium whitespace-nowrap transition-[color,background-color,border-color,transform] duration-200 select-none focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring active:translate-y-px disabled:pointer-events-none disabled:opacity-50 aria-invalid:ring-destructive/30 [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4",
  {
    variants: {
      variant: {
        default: 'bg-primary text-primary-foreground hover:bg-primary-hover',
        destructive: 'bg-destructive text-white hover:bg-red-700',
        outline:
          'bg-mist text-accent-foreground hover:bg-gray-200 dark:hover:bg-gray-700',
        secondary:
          'bg-secondary text-secondary-foreground hover:bg-gray-200 dark:hover:bg-gray-700',
        line: 'border-2 border-primary text-primary hover:bg-mist dark:border-blue-300 dark:text-blue-300',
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
