import {
  Copy,
  Fingerprint,
  Folder,
  Laptop,
  LayoutGrid,
  List,
  Monitor,
  MonitorSmartphone,
  Smartphone,
  Trash2,
  Users,
  Check,
  type LucideIcon,
} from 'lucide-react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { motion, useReducedMotion } from 'motion/react'
import { useEffect, useReducer, useRef, useState, type ReactNode } from 'react'
import { Link } from 'react-router'
import { twMerge } from 'tailwind-merge'
import { auth, errorText, startDemo } from '../api'
import { Button, buttonVariants } from '../components/button'
import { FileTile } from '../components/file-icon'
import { Segment, SegmentedGroup } from '../components/segmented'
import { Wordmark } from '../components/wordmark'
import { link } from '../ui'

const N = 24
const TICK = 45
const PING = 36 // ticks the phone keeps a new arrival highlighted

type Item = {
  name: string
  size?: string
  isDir?: boolean
  trashed?: boolean
  // Set while something is happening: ticks since it began, when it lands, and the changed block.
  age?: number
  landAt?: number
  edit?: number
}

const start: Item[] = [
  { name: 'Contracts', isDir: true },
  { name: 'Design', isDir: true },
  { name: 'project-notes.txt', size: '30 KB' },
  { name: 'backup.zip', size: '1.4 GB' },
]
const samples: Item[] = [
  { name: 'launch-photo.jpg', size: '3.2 MB' },
  { name: 'budget-2027.xlsx', size: '84 KB' },
  { name: 'demo-cut.mp4', size: '212 MB' },
]

const pages = {
  files: ['Files', Folder, 'My files', 'Put a file in and watch the phone.'],
  shared: [
    'Shared',
    Users,
    'Shared',
    'Share a folder with people who can view or edit. A public link can have a password, an expiry date and a download limit.',
  ],
  trash: [
    'Trash',
    Trash2,
    'Trash',
    'Deleted files stay here for 30 days. So does every older version of a file you changed.',
  ],
  devices: [
    'Devices',
    MonitorSmartphone,
    'Devices',
    'See every device that is signed in, and sign out one you no longer use.',
  ],
} as const
type Page = keyof typeof pages

type State = {
  files: Item[]
  phone: string[]
  page: Page
  say: string
}
type Action =
  | { type: 'tick' }
  | { type: 'page'; page: Page }
  | { type: 'add'; name: string; still: boolean }
  | { type: 'edit'; name: string; block: number; still: boolean }
  | { type: 'delete'; name: string }
  | { type: 'restore'; name: string }

const initial: State = {
  files: start,
  phone: start.map((f) => f.name),
  page: 'files',
  say: pages.files[3],
}

/** Moves every busy file on by one tick; a file that reaches landAt turns up on the phone. */
function advance(s: State): State {
  let { phone, say } = s
  const files = s.files.map((f) => {
    if (f.age === undefined) return f
    const age = f.age + 1
    if (age === f.landAt) {
      if (!phone.includes(f.name)) phone = [...phone, f.name]
      say =
        f.edit === undefined
          ? `${f.name} is on the phone too.`
          : `The phone has the new version. 1 of ${N} blocks was sent.`
    }
    return age < f.landAt! + PING
      ? { ...f, age }
      : { ...f, age: undefined, edit: undefined }
  })
  return { ...s, files, phone, say }
}

function reducer(s: State, a: Action): State {
  if (a.type === 'tick') return advance(s)
  if (a.type === 'page') return { ...s, page: a.page, say: pages[a.page][3] }
  const f = [...s.files, ...samples].find((x) => x.name === a.name)
  if (!f) return s
  const rest = s.files.filter((x) => x.name !== a.name)
  if (a.type === 'delete' || a.type === 'restore') {
    const trashed = a.type === 'delete'
    const others = s.phone.filter((n) => n !== a.name)
    return {
      ...s,
      files: [...rest, { name: f.name, size: f.size, isDir: f.isDir, trashed }],
      phone: trashed ? others : [...others, a.name],
      say: trashed
        ? `${a.name} is in the trash for 30 days.`
        : `${a.name} is back on both devices.`,
    }
  }
  let next: Item
  if (a.type === 'add') {
    if (s.files.some((x) => x.name === a.name)) return s
    next = { ...f, age: 0, landAt: N + 10 }
  } else {
    if (f.edit !== undefined) return s
    next = { ...f, age: 0, landAt: 30, edit: a.block }
  }
  // Reduced motion: stop one tick short of landing, then land at once.
  if (a.still) next.age = next.landAt! - 1
  const state: State = {
    ...s,
    page: 'files',
    files:
      a.type === 'add'
        ? [...s.files, next]
        : s.files.map((x) => (x === f ? next : x)),
    say:
      a.type === 'add'
        ? `Sending ${a.name} block by block.`
        : 'One part changed, so only that block is sent.',
  }
  return a.still ? advance(state) : state
}

const tileShape =
  'grid size-10 shrink-0 place-items-center rounded-[3px] text-on-tile [clip-path:polygon(0_0,70%_0,100%_30%,100%_100%,0_100%)]'
const iconTile = (Icon: LucideIcon, fill: string) => (
  <span aria-hidden="true" className={`${tileShape} ${fill}`}>
    <Icon strokeWidth={1.75} className="size-5" />
  </span>
)
const arrive = { opacity: 0, y: 8 }
const soft = 'text-gray-600 dark:text-gray-400'
const line = 'border-gray-300 dark:border-gray-800'
const lineY = 'divide-y divide-gray-300 dark:divide-gray-800'
const heading =
  'font-display font-bold tracking-tight text-primary dark:text-marigold'

const cta = (variant: 'default' | 'ghost', className = '') =>
  twMerge(
    buttonVariants({ variant }),
    'h-auto px-4 py-3 text-base pointer-coarse:h-auto',
    variant === 'default' ? 'px-5' : 'hover:bg-white dark:hover:bg-gray-900',
    className,
  )

function Row({
  tile,
  name,
  meta,
  grid,
  fresh,
  extra,
  children,
}: {
  tile: ReactNode
  name: string
  meta?: string
  grid?: boolean
  fresh?: boolean
  extra?: ReactNode
  children?: ReactNode
}) {
  return (
    <motion.li
      layout="position"
      initial={fresh && arrive}
      animate={{ opacity: 1, y: 0 }}
      transition={{ duration: 0.24, ease: 'easeOut' }}
      className={
        grid
          ? `flex min-w-0 flex-col items-start gap-3 rounded-xl border p-3 ${line}`
          : 'flex items-center gap-3 px-5 py-2.5 lg:pr-[125px]'
      }
    >
      {tile}
      <div className={grid ? 'w-full min-w-0' : 'min-w-0 flex-1'}>
        <p className="truncate font-medium">{name}</p>
        {extra}
      </div>
      {!grid && meta && (
        <span className={`hidden text-sm sm:block ${soft}`}>{meta}</span>
      )}
      {!grid && children && <span className="flex gap-1.5">{children}</span>}
    </motion.li>
  )
}

/** Offered only where the server has a demo account. */
function ExploreDemo({ className }: { className: string }) {
  const offered = useQuery({
    queryKey: ['demo'],
    queryFn: () => auth.startDemo({ checkOnly: true }),
    retry: false,
    staleTime: Infinity,
  })
  // Success signs this tab in, and RequireGuest then moves on to the files.
  const m = useMutation({ mutationFn: startDemo })
  if (!offered.isSuccess) return null
  return (
    <>
      <button
        type="button"
        disabled={m.isPending}
        onClick={() => m.mutate()}
        className={className}
      >
        {m.isPending ? 'Opening the demo…' : 'Explore the demo'}
      </button>
      <p role="alert" className="w-full empty:hidden">
        {m.error && `The demo could not be opened. ${errorText(m.error)}`}
      </p>
    </>
  )
}

export default function Home() {
  const [{ files, phone, page, say }, dispatch] = useReducer(reducer, initial)
  const [view, setView] = useState<'list' | 'grid'>('list')
  const [over, setOver] = useState(false)
  const still = !!useReducedMotion()
  const title = useRef<HTMLHeadingElement>(null)

  // Seven files do not fit on the phone, so keep the newest in view.
  const screen = useRef<HTMLDivElement>(null)
  useEffect(() => {
    screen.current?.scrollTo({
      top: screen.current.scrollHeight,
      behavior: still ? 'auto' : 'smooth',
    })
  }, [phone.length, still])

  const busy = files.some((f) => f.age !== undefined)
  useEffect(() => {
    if (!busy) return
    const id = setInterval(() => dispatch({ type: 'tick' }), TICK)
    return () => clearInterval(id)
  }, [busy])

  const tray = samples.filter((s) => !files.some((f) => f.name === s.name))
  const kept = files.filter((f) => !f.trashed)
  const trashed = files.filter((f) => f.trashed)
  const grid = page === 'files' && view === 'grid'
  const add = (name: string) => dispatch({ type: 'add', name, still })
  // The pressed button disappears with its row, so keep keyboard focus in the demo.
  const move = (type: 'delete' | 'restore', name: string) => {
    dispatch({ type, name })
    title.current?.focus()
  }

  return (
    // A file dropped anywhere on the page must not make the browser open it.
    <div
      onDragOver={(e) => e.preventDefault()}
      onDrop={(e) => e.preventDefault()}
      className="min-h-dvh bg-mist text-base text-on-tile dark:bg-gray-950 dark:text-gray-100"
    >
      <header className="mx-auto flex max-w-[1240px] items-center justify-between px-5 py-5 md:px-8">
        <Wordmark />
        <Link to="/login" className={cta('ghost', 'py-2.5')}>
          Sign in
        </Link>
      </header>

      <main className="mx-auto max-w-[1240px] px-5 md:px-8">
        <section className="grid items-start gap-6 pt-8 pb-10 md:grid-cols-[1.35fr_1fr] md:gap-12 md:pt-12 lg:items-end">
          <h1
            className={`${heading} text-[44px] leading-[1.02] tracking-[-0.03em] sm:text-6xl sm:leading-none lg:text-[min(70px,5.5vw)]`}
          >
            Put a file in.
            <br />
            Find it everywhere.
          </h1>
          <div className="md:pb-2">
            <p className="max-w-[42ch] text-lg leading-relaxed">
              SyncVault keeps your files the same on your computers and in your
              browser. When you change a file, only the part that changed is
              sent.
            </p>
            <div className="mt-5 flex flex-wrap gap-2.5">
              <Link to="/signup" className={cta('default', 'max-sm:flex-1')}>
                Create an account
              </Link>
              <ExploreDemo
                className={cta(
                  'ghost',
                  'bg-white max-sm:flex-1 dark:bg-gray-900',
                )}
              />
            </div>
            {/* On its own line, so the demo button arriving cannot push the window below down. */}
            <a
              href="https://github.com/shreyaspachpor/syncvault"
              className={`${link} mt-4 inline-block`}
            >
              Source on GitHub
            </a>
          </div>
        </section>

        <section aria-label="Try SyncVault">
          <div className="mb-4 flex flex-wrap items-center gap-x-3 gap-y-2.5">
            <p className="mr-1 font-medium">
              Try it.{' '}
              <span className="hidden md:inline">
                Drag a file into the window, or click one.
              </span>
              <span className="md:hidden">Tap a file to put it in.</span>
            </p>
            <div className="flex flex-wrap gap-2.5">
              {tray.map((f) => (
                <button
                  key={f.name}
                  type="button"
                  draggable
                  onDragStart={(e) =>
                    e.dataTransfer.setData('text/plain', f.name)
                  }
                  onClick={(e) => {
                    const b = e.currentTarget
                    const next =
                      b.nextElementSibling ?? b.previousElementSibling
                    add(f.name)
                    ;((next as HTMLElement | null) ?? title.current)?.focus()
                  }}
                  className="flex cursor-grab items-center gap-2.5 rounded-[10px] bg-white py-1.5 pr-4 pl-1.5 font-medium transition-transform duration-150 hover:-translate-y-[3px] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring active:translate-y-px dark:bg-gray-900"
                >
                  <FileTile name={f.name} />
                  {f.name}
                </button>
              ))}
              {!tray.length && (
                <span className={soft}>All in. Now change or delete one.</span>
              )}
            </div>
          </div>

          <div className="relative lg:pb-24">
            <div
              onDragOver={(e) => {
                e.preventDefault()
                setOver(true)
              }}
              onDragLeave={(e) => {
                if (!e.currentTarget.contains(e.relatedTarget as Node | null))
                  setOver(false)
              }}
              onDrop={(e) => {
                e.preventDefault()
                setOver(false)
                add(e.dataTransfer.getData('text/plain'))
              }}
              className={`flex flex-col overflow-hidden rounded-xl border bg-white md:h-[470px] md:flex-row lg:mr-[150px] dark:bg-gray-900 ${line} ${over ? 'outline-3 outline-marigold' : ''}`}
            >
              <div className="bg-sidebar p-3 text-white md:w-[196px] md:flex-none md:p-4">
                <nav aria-label="Demo pages" className="flex gap-1 md:flex-col">
                  {(Object.keys(pages) as Page[]).map((p) => {
                    const [label, Icon] = pages[p]
                    return (
                      <button
                        key={p}
                        type="button"
                        aria-current={p === page ? 'page' : undefined}
                        onClick={() => dispatch({ type: 'page', page: p })}
                        className={`relative flex h-10 flex-1 cursor-pointer items-center justify-center gap-1.5 rounded-lg px-1 text-xs font-medium outline-none focus-visible:ring-2 focus-visible:ring-marigold focus-visible:ring-inset sm:gap-3 sm:px-2 sm:text-sm md:flex-none md:justify-start md:px-3 ${p === page ? 'bg-white/10 text-white' : 'text-sidebar-muted hover:bg-white/10 hover:text-white'}`}
                      >
                        {p === page && (
                          <motion.span
                            aria-hidden="true"
                            layoutId="home-nav"
                            transition={{ duration: 0.22, ease: 'easeOut' }}
                            className="absolute inset-y-0 left-0 hidden w-[3px] rounded-full bg-marigold md:block"
                          />
                        )}
                        <Icon
                          aria-hidden="true"
                          className="size-[18px] shrink-0"
                        />
                        {label}
                      </button>
                    )
                  })}
                </nav>
              </div>
              <div className="flex min-w-0 flex-1 flex-col">
                <div className="flex items-center justify-between gap-3 px-5 pt-5 pb-3 lg:pr-[125px]">
                  <h2
                    ref={title}
                    tabIndex={-1}
                    className="font-display text-2xl font-bold tracking-tight outline-none"
                  >
                    {pages[page][2]}
                  </h2>
                  <SegmentedGroup
                    label="View"
                    className={page === 'files' ? '' : 'invisible'}
                  >
                    {(['list', 'grid'] as const).map((v) => {
                      const Icon = v === 'list' ? List : LayoutGrid
                      return (
                        <Segment
                          key={v}
                          active={view === v}
                          aria-label={v === 'list' ? 'List view' : 'Grid view'}
                          onClick={() => setView(v)}
                          className="h-10 w-10 px-0"
                        >
                          <Icon aria-hidden="true" />
                        </Segment>
                      )
                    })}
                  </SegmentedGroup>
                </div>
                <ul
                  className={`min-h-[300px] flex-1 overflow-y-auto ${grid ? 'grid grid-cols-[repeat(auto-fill,minmax(132px,1fr))] content-start gap-3 p-4 lg:pr-[125px]' : `border-t ${line} ${lineY}`}`}
                >
                  {page === 'files' &&
                    kept.map((f) => {
                      const sent =
                        f.edit === undefined ? Math.min(f.age ?? N, N) : N
                      return (
                        <Row
                          key={f.name}
                          grid={grid}
                          fresh={f.age === 0}
                          tile={<FileTile name={f.name} isDir={f.isDir} />}
                          name={f.name}
                          meta={f.size}
                          extra={
                            (sent < N || f.edit !== undefined) && (
                              <span
                                aria-hidden="true"
                                className="mt-1.5 flex gap-0.5"
                              >
                                {Array.from({ length: N }, (_, i) => (
                                  <i
                                    key={i}
                                    className={`h-3 max-w-3 flex-1 ${i === f.edit ? 'bg-marigold' : `bg-primary dark:bg-blue-400 ${i < sent ? '' : 'opacity-20'}`}`}
                                  />
                                ))}
                              </span>
                            )
                          }
                        >
                          {f.size && sent === N && (
                            <>
                              <Button
                                variant="outline"
                                className="px-3"
                                aria-label={`Change ${f.name}`}
                                onClick={() =>
                                  dispatch({
                                    type: 'edit',
                                    name: f.name,
                                    block: 5 + Math.floor(Math.random() * 14),
                                    still,
                                  })
                                }
                              >
                                Change
                              </Button>
                              <Button
                                variant="outline"
                                className="px-3"
                                aria-label={`Delete ${f.name}`}
                                onClick={() => move('delete', f.name)}
                              >
                                Delete
                              </Button>
                            </>
                          )}
                        </Row>
                      )
                    })}
                  {page === 'trash' &&
                    trashed.map((f) => (
                      <Row
                        key={f.name}
                        tile={<FileTile name={f.name} isDir={f.isDir} />}
                        name={f.name}
                        meta="30 days left"
                      >
                        <Button
                          variant="outline"
                          className="px-3"
                          aria-label={`Restore ${f.name}`}
                          onClick={() => move('restore', f.name)}
                        >
                          Restore
                        </Button>
                      </Row>
                    ))}
                  {page === 'trash' && !trashed.length && (
                    <li className={`px-5 py-12 ${soft}`}>
                      Trash is empty. Delete a file in Files and it lands here.
                    </li>
                  )}
                  {page === 'shared' && (
                    <>
                      <Row
                        tile={<FileTile name="Design" isDir />}
                        name="Design"
                        meta="You can edit"
                      />
                      <Row
                        tile={<FileTile name="Contracts" isDir />}
                        name="Contracts"
                        meta="Shared by you"
                      />
                    </>
                  )}
                  {page === 'devices' && (
                    <>
                      <Row
                        tile={iconTile(Laptop, 'bg-tile-doc')}
                        name="Work laptop"
                        meta="Live"
                      />
                      <Row
                        tile={iconTile(Smartphone, 'bg-tile-image')}
                        name="Phone"
                        meta="Live"
                      />
                    </>
                  )}
                </ul>
              </div>
            </div>

            <div className="mt-8 flex flex-col gap-8 lg:mt-0 lg:block">
              <p
                aria-live="polite"
                className="max-w-[34ch] font-display text-2xl leading-snug font-semibold tracking-tight text-primary lg:absolute lg:bottom-0 lg:left-0 lg:max-w-[44ch] dark:text-marigold"
              >
                {say}
              </p>
              <div
                role="img"
                aria-label="A phone showing the same files"
                className="mx-auto flex h-[430px] w-[250px] flex-none flex-col overflow-hidden rounded-[34px] border-[7px] border-on-tile bg-white lg:absolute lg:right-0 lg:bottom-0 lg:h-[490px] dark:border-gray-700 dark:bg-gray-900"
              >
                <div className="bg-sidebar px-4 pt-6 pb-3 font-display font-semibold text-white">
                  My files
                </div>
                <div ref={screen} className="min-h-0 flex-1 overflow-hidden">
                  {phone.map((name) => {
                    const f = files.find((x) => x.name === name)!
                    const ping = f.age !== undefined && f.age >= f.landAt!
                    return (
                      <motion.div
                        key={name}
                        initial={ping && !still && arrive}
                        animate={{ opacity: 1, y: 0 }}
                        transition={{ duration: 0.24, ease: 'easeOut' }}
                        className={`flex items-center gap-2.5 border-b px-3 py-2 ${line} ${ping ? 'bg-marigold-soft' : ''}`}
                      >
                        <FileTile name={name} isDir={f.isDir} />
                        <span className="min-w-0 flex-1 truncate text-sm font-medium">
                          {name}
                        </span>
                        {ping && (
                          <Check className="size-4 text-primary dark:text-marigold" />
                        )}
                      </motion.div>
                    )
                  })}
                </div>
                <div
                  className={`flex justify-between border-t px-6 pt-3 pb-4 *:size-5 ${line} ${soft}`}
                >
                  <Folder className="text-primary dark:text-marigold" />
                  <Users />
                  <Trash2 />
                  <MonitorSmartphone />
                </div>
              </div>
            </div>
          </div>
        </section>

        <section className="grid gap-8 py-20 md:grid-cols-[1fr_1.7fr] md:gap-16 md:py-28">
          <h2 className={`${heading} text-4xl leading-tight`}>
            The parts you can’t see in the window
          </h2>
          <dl className={`border-y ${line} ${lineY}`}>
            {[
              [
                <FileTile name="Vault" isDir vault />,
                'Encrypted vaults',
                'Files in a vault are encrypted on your device, so the server cannot read what is in them. File names are not hidden.',
              ],
              [
                iconTile(Monitor, 'bg-tile-doc'),
                'A folder on your computer',
                'The desktop app for Windows and Linux keeps one folder in sync. Work in it as you would in any other folder.',
              ],
              [
                iconTile(Copy, 'bg-tile-image'),
                'Two edits, two copies',
                'If two devices change the same file at once, both copies are kept.',
              ],
              [
                iconTile(Fingerprint, 'bg-tile-sheet'),
                'Passkeys',
                'Sign in with your fingerprint, face or device PIN.',
              ],
            ].map(([tile, term, text]) => (
              <div key={term as string} className="flex gap-4 py-5">
                {tile}
                <div>
                  <dt className="text-lg font-semibold">{term}</dt>
                  <dd className={`mt-1 max-w-[60ch] ${soft}`}>{text}</dd>
                </div>
              </div>
            ))}
          </dl>
        </section>
      </main>

      <footer className="bg-sidebar text-white">
        <div className="mx-auto flex max-w-[1240px] flex-col gap-6 px-5 py-12 md:flex-row md:items-center md:justify-between md:px-8">
          <p className="font-display text-2xl font-semibold tracking-tight">
            Now put one of your own files in.
          </p>
          <div className="flex flex-wrap gap-2.5">
            <Link
              to="/signup"
              className={cta(
                'default',
                'bg-marigold text-on-tile hover:bg-marigold/90 focus-visible:outline-marigold',
              )}
            >
              Create an account
            </Link>
            <ExploreDemo
              className={cta(
                'ghost',
                'bg-white/10 hover:bg-white/20 hover:text-white focus-visible:outline-marigold dark:bg-white/10 dark:hover:bg-white/20',
              )}
            />
            <Link
              to="/login"
              className={cta(
                'ghost',
                'hover:bg-white/10 hover:text-white focus-visible:outline-marigold dark:hover:bg-white/10',
              )}
            >
              Sign in
            </Link>
          </div>
        </div>
      </footer>
    </div>
  )
}
