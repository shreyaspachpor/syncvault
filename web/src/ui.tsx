import {
  useEffect,
  useId,
  useRef,
  type InputHTMLAttributes,
  type ReactNode,
} from 'react'

const focus =
  'focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-600'
export const btn = `inline-flex items-center justify-center rounded-md px-4 py-2 text-sm font-medium disabled:opacity-60 ${focus}`
export const primary = `${btn} bg-blue-600 text-white hover:bg-blue-700`
export const secondary = `${btn} border border-gray-300 hover:bg-gray-100 dark:border-gray-700 dark:hover:bg-gray-800`
export const danger = `${btn} bg-red-600 text-white hover:bg-red-700`
export const link = `rounded text-sm text-blue-700 underline hover:no-underline dark:text-blue-400 ${focus}`
export const input = `w-full rounded-md border border-gray-300 bg-white px-3 py-2 text-sm dark:border-gray-700 dark:bg-gray-900 ${focus}`

export function Field({
  label,
  hint,
  ...props
}: { label: string; hint?: string } & InputHTMLAttributes<HTMLInputElement>) {
  const id = useId()
  return (
    <div className="flex flex-col gap-1">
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
        <p id={`${id}-hint`} className="text-xs text-gray-500">
          {hint}
        </p>
      )}
    </div>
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

export function AuthCard({
  title,
  children,
}: {
  title: string
  children: ReactNode
}) {
  return (
    <main className="flex min-h-screen items-center justify-center p-4">
      <div className="flex w-full max-w-sm flex-col gap-5 rounded-xl border border-gray-200 p-6 dark:border-gray-800">
        <div>
          <p className="text-sm font-semibold text-blue-600">SyncVault</p>
          <h1 className="text-2xl font-bold">{title}</h1>
        </div>
        {children}
      </div>
    </main>
  )
}

const modalBox =
  'm-auto w-[min(28rem,calc(100vw-2rem))] rounded-xl border border-gray-200 p-6'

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
      className={`${className} bg-white text-gray-900 backdrop:bg-black/50 dark:border-gray-800 dark:bg-gray-950 dark:text-gray-100`}
    >
      <h2 id={id} className="mb-3 text-lg font-semibold">
        {title}
      </h2>
      {children}
    </dialog>
  )
}
