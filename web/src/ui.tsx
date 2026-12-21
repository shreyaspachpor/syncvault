import { ChevronDown } from 'lucide-react'
import {
  useEffect,
  useId,
  useRef,
  type InputHTMLAttributes,
  type ReactNode,
  type SelectHTMLAttributes,
} from 'react'
import { AuthShell } from './components/auth-card'
import { Wordmark } from './components/wordmark'

const focus =
  'focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring'
export const link = `rounded text-sm font-medium text-blue-700 underline-offset-4 hover:underline dark:text-blue-300 ${focus}`
/** Text input look; also fits <textarea>. Solid background, 16px on phones so iOS does not zoom. */
export const input = `h-10 w-full rounded-lg border border-input bg-white px-3 text-base text-gray-900 transition-colors placeholder:text-gray-500 hover:border-gray-400 focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/30 focus-visible:outline-none disabled:opacity-50 sm:text-sm pointer-coarse:h-11 dark:bg-gray-950 dark:text-gray-100 dark:hover:border-gray-600`

export function Field({
  label,
  hint,
  ...props
}: { label: string; hint?: string } & InputHTMLAttributes<HTMLInputElement>) {
  const id = useId()
  return (
    <div className="flex flex-col gap-1.5">
      <label htmlFor={id} className="text-sm font-medium">
        {label}
      </label>
      <input
        id={id}
        className={input}
        aria-describedby={hint ? `${id}-hint` : undefined}
        {...props}
      />
      {hint && (
        <p
          id={`${id}-hint`}
          className="text-[13px] text-gray-600 dark:text-gray-300"
        >
          {hint}
        </p>
      )}
    </div>
  )
}

/** A native <select> with our look (pass an aria-label or wrap it in a label). */
export function Select({
  className = '',
  children,
  ...props
}: SelectHTMLAttributes<HTMLSelectElement>) {
  return (
    <span className="relative inline-block">
      <select
        className={`${input} cursor-pointer appearance-none pr-9 ${className}`}
        {...props}
      >
        {children}
      </select>
      <ChevronDown
        aria-hidden="true"
        className="pointer-events-none absolute top-1/2 right-3 size-4 -translate-y-1/2 text-gray-500"
      />
    </span>
  )
}

/** Always rendered so screen readers announce messages that appear later. */
export function ErrorText({ children }: { children: ReactNode }) {
  return (
    <p role="alert" className="min-h-5 text-sm text-red-600 dark:text-red-400">
      {children}
    </p>
  )
}

/** The sign-in / sign-up / link-device layout: a scene of syncing blocks with the form on a glass card. */
export function AuthCard({
  title,
  children,
}: {
  title: string
  children: ReactNode
}) {
  return (
    <AuthShell>
      <div className="flex flex-col gap-5 p-7 sm:p-9">
        <div className="flex flex-col gap-4">
          <Wordmark />
          <h1 className="text-2xl font-semibold tracking-tight">{title}</h1>
        </div>
        {children}
      </div>
    </AuthShell>
  )
}

const modalBox =
  'm-auto w-[min(28rem,calc(100vw-2rem))] rounded-xl border border-gray-200 p-6 shadow-2xl'

/** A modal <dialog>; open/close is driven by the open prop, Esc calls onClose. className replaces the box styling (e.g. a side panel). */
export function Modal({
  open,
  onClose,
  title,
  children,
  className = modalBox,
}: {
  open: boolean
  onClose: () => void
  title: string
  children: ReactNode
  className?: string
}) {
  const ref = useRef<HTMLDialogElement>(null)
  const id = useId()
  useEffect(() => {
    const d = ref.current
    if (open && !d?.open) d?.showModal()
    if (!open && d?.open) d.close()
  }, [open])
  return (
    <dialog
      ref={ref}
      aria-labelledby={id}
      onClose={onClose}
      className={`${className} bg-white text-gray-900 backdrop:bg-gray-950/50 dark:border-gray-800 dark:bg-gray-900 dark:text-gray-100`}
    >
      <h2 id={id} className="mb-3 text-base font-semibold">
        {title}
      </h2>
      {children}
    </dialog>
  )
}
