import { ChevronDown } from 'lucide-react'
import { motion } from 'motion/react'
import {
  useEffect,
  useId,
  useRef,
  type InputHTMLAttributes,
  type ReactNode,
  type SelectHTMLAttributes,
} from 'react'
import { Link, useLocation } from 'react-router'
import { Wordmark } from './components/wordmark'

const focus =
  'focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring'
export const link = `rounded text-sm font-medium text-blue-700 underline-offset-4 hover:underline dark:text-blue-300 ${focus}`
/** Text input look; also fits <textarea>. Solid background, 16px on phones so iOS does not zoom. */
export const input = `h-10 w-full rounded-[10px] border border-input bg-white px-3 text-base text-gray-900 transition-colors placeholder:text-gray-500 hover:border-gray-600 focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/30 focus-visible:outline-none disabled:opacity-50 sm:text-sm pointer-coarse:h-11 dark:bg-gray-950 dark:text-gray-100 dark:hover:border-gray-400`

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

// The two back folders: straight on sign-in, shuffled on sign-up.
const poses = [
  [
    { rotate: 0, x: 0, y: 0 },
    { rotate: 3, x: 10, y: -4 },
  ],
  [
    { rotate: 0, x: 0, y: 0 },
    { rotate: -2, x: -8, y: 2 },
  ],
]
const shuffle = { duration: 0.32, ease: [0.2, 0.8, 0.2, 1] as const }
const ear = '[clip-path:polygon(12%_0,88%_0,100%_100%,0_100%)]'

/** A tab on the front folder. The slant is on a backing layer so it does not clip the focus outline. */
function Tab({
  to,
  active,
  className,
  children,
}: {
  to?: string
  active: boolean
  className: string
  children: ReactNode
}) {
  const state: unknown = useLocation().state
  const box = `relative isolate flex h-12 items-center whitespace-nowrap ${active ? 'text-gray-900 dark:text-gray-100' : 'text-on-tile hover:underline'} ${className}`
  const content = (
    <>
      <span
        aria-hidden="true"
        className={`absolute inset-x-0 top-0 -bottom-px -z-10 [clip-path:polygon(0_0,88%_0,100%_100%,0_100%)] ${active ? 'bg-white dark:bg-gray-900' : 'bg-marigold'}`}
      />
      {children}
    </>
  )
  if (!to) return <p className={box}>{content}</p>
  return (
    <Link
      to={to}
      // Keeps where to return to after signing in.
      state={state}
      aria-current={active ? 'page' : undefined}
      className={`${box} focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-marigold`}
    >
      {content}
    </Link>
  )
}

/** The sign-in / sign-up / link-device layout: the form is a folder, with two more peeking out behind it. */
export function AuthCard({
  title,
  children,
}: {
  title: string
  children: ReactNode
}) {
  const { pathname } = useLocation()
  const up = pathname === '/signup'
  const account = up || pathname === '/login'
  const tabs = 'pr-10 pl-6 max-[359px]:pr-6 max-[359px]:pl-4'
  return (
    <div className="flex min-h-dvh flex-col items-center overflow-x-clip bg-sidebar px-4 pt-8 pb-10">
      <Wordmark onPine className="text-xl text-white" />
      <main className="relative my-auto w-full max-w-[470px] pt-24">
        {poses.map((pose, i) => (
          <motion.div
            key={i}
            aria-hidden="true"
            initial={pose[up ? 0 : 1]}
            animate={pose[up ? 1 : 0]}
            transition={shuffle}
            className={`absolute ${i ? 'inset-x-1.5 top-14 bottom-3' : 'inset-x-3 top-8 bottom-6'}`}
          >
            <div
              className={`-mb-px w-36 ${ear} ${i ? 'mx-auto h-9 bg-tile-image' : 'mr-10 ml-auto h-10 bg-tile-doc'}`}
            />
            <div className={`h-full ${i ? 'bg-tile-image' : 'bg-tile-doc'}`} />
          </motion.div>
        ))}
        <div className="relative">
          {account ? (
            <nav aria-label="Account" className="flex text-base font-semibold">
              <Tab to="/login" active={!up} className={tabs}>
                Sign in
              </Tab>
              <Tab
                to="/signup"
                active={up}
                className="-ml-3 pr-10 pl-7 max-[359px]:pr-6 max-[359px]:pl-5"
              >
                Create an account
              </Tab>
            </nav>
          ) : (
            <div className="flex text-base font-semibold">
              <Tab active className={tabs}>
                Link a device
              </Tab>
            </div>
          )}
          <div className="bg-white p-6 pt-8 sm:p-9 dark:bg-gray-900">
            {/* An empty error line takes no room, but stays in the page so it is announced. */}
            <motion.div
              initial={{ y: 26 }}
              animate={{ y: 0 }}
              transition={{ duration: 0.26, ease: 'easeOut' }}
              className="flex flex-col gap-4 [&_[role=alert]:empty]:-mt-4 [&_[role=alert]:empty]:min-h-0 [&_input]:h-11 [&_input]:text-base"
            >
              <h1 className="mb-2 font-display text-4xl font-bold tracking-[-0.03em]">
                {title}
              </h1>
              {children}
            </motion.div>
          </div>
        </div>
      </main>
    </div>
  )
}

const modalBox =
  'm-auto w-[min(28rem,calc(100vw-2rem))] rounded-xl border border-gray-200 p-6 shadow-xl'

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
      <h2 id={id} className="mb-3 font-display text-lg font-semibold">
        {title}
      </h2>
      {children}
    </dialog>
  )
}
