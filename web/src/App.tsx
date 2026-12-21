import { useMutation, useQuery } from '@tanstack/react-query'
import { useEffect, useState, useSyncExternalStore } from 'react'
import {
  Folder,
  KeyRound,
  LogOut,
  MonitorSmartphone,
  Settings2,
  Trash2,
  Users,
} from 'lucide-react'
import {
  BrowserRouter,
  Navigate,
  NavLink,
  Outlet,
  Route,
  Routes,
  useLocation,
  useParams,
} from 'react-router'
import {
  account,
  addPasskey,
  errorText,
  passkeysSupported,
  signOut,
  useSession,
} from './api'
import { startLive, useLiveStatus } from './live'
import Devices from './pages/Devices'
import Files from './pages/Files'
import LinkDevice from './pages/LinkDevice'
import Login from './pages/Login'
import Settings from './pages/Settings'
import Shared from './pages/Shared'
import Signup from './pages/Signup'
import Trash from './pages/Trash'
import { twMerge } from 'tailwind-merge'
import { Button } from './components/button'
import { Progress, SuccessTick } from './components/feedback'
import { Wordmark } from './components/wordmark'
import { fmtBytes } from './format'
import { ErrorText } from './ui'

function Loading() {
  return (
    <p role="status" className="p-6 text-sm text-gray-500">
      Loading…
    </p>
  )
}

function RequireAuth() {
  const { status } = useSession()
  const location = useLocation()
  if (status === 'loading') return <Loading />
  if (status === 'signedIn') return <Outlet />
  // Come back here after signing in (e.g. /link-device opened by the desktop app).
  return <Navigate to="/login" replace state={{ from: location }} />
}

function RequireGuest() {
  const { status } = useSession()
  const from = (
    useLocation().state as {
      from?: { pathname: string; search: string }
    } | null
  )?.from
  if (status === 'loading') return <Loading />
  if (status !== 'signedIn') return <Outlet />
  return <Navigate to={from ? from.pathname + from.search : '/'} replace />
}

function AddPasskeyPrompt() {
  const [show, setShow] = useState(
    () =>
      passkeysSupported &&
      sessionStorage.getItem('sv.offer_passkey') === '1' &&
      !localStorage.getItem('sv.passkey_prompt_dismissed'),
  )
  const m = useMutation({
    mutationFn: addPasskey,
    onSuccess: () => {
      sessionStorage.removeItem('sv.offer_passkey')
      setShow(false)
    },
  })
  if (m.isSuccess)
    return (
      <p
        role="status"
        className="mb-6 flex items-center gap-2 text-sm text-green-700 dark:text-green-400"
      >
        <SuccessTick />
        Passkey added. Next time, sign in with your fingerprint, face or PIN.
      </p>
    )
  if (!show) return null
  return (
    <section
      aria-labelledby="passkey-prompt"
      className="mb-6 flex flex-col gap-3 rounded-xl border border-gray-200 bg-gray-50 p-4 sm:flex-row sm:items-center dark:border-gray-800 dark:bg-gray-900"
    >
      <KeyRound
        aria-hidden="true"
        className="hidden size-5 shrink-0 text-blue-600 sm:block dark:text-blue-400"
      />
      <div className="flex-1">
        <h2 id="passkey-prompt" className="font-semibold">
          Sign in faster with a passkey
        </h2>
        <p className="text-sm text-gray-500">
          Use your fingerprint, face or device PIN instead of a password.
        </p>
        <ErrorText>{m.error && errorText(m.error)}</ErrorText>
      </div>
      <div className="flex flex-wrap gap-2">
        <Button disabled={m.isPending} onClick={() => m.mutate()}>
          {m.isPending ? 'Waiting for passkey…' : 'Add a passkey'}
        </Button>
        <Button
          variant="outline"
          onClick={() => {
            localStorage.setItem('sv.passkey_prompt_dismissed', '1')
            sessionStorage.removeItem('sv.offer_passkey')
            setShow(false)
          }}
        >
          Not now
        </Button>
      </div>
    </section>
  )
}

function LiveIndicator() {
  const status = useLiveStatus()
  const live = status === 'live'
  return (
    <span
      aria-live="polite"
      className="flex items-center gap-2 text-[13px] text-gray-600 dark:text-gray-400"
    >
      <span
        aria-hidden="true"
        className={`size-2 rounded-full ${live ? 'bg-green-600 dark:bg-green-500' : 'bg-amber-600 dark:bg-amber-500'}`}
      />
      {live
        ? 'Live'
        : status === 'connecting'
          ? 'Connecting…'
          : 'Reconnecting…'}
    </span>
  )
}

function StorageMeter() {
  const q = useQuery({
    queryKey: ['usage'],
    queryFn: () => account.getUsage({}),
  })
  if (!q.data) return null
  const used = Number(q.data.usedBytes)
  const quota = Number(q.data.quotaBytes)
  return (
    <div className="flex flex-col gap-2">
      <Progress label="Storage used" value={used} max={quota || 1} />
      <p className="text-[13px] text-gray-500 tabular-nums">
        {fmtBytes(used)} of {fmtBytes(quota)} used
      </p>
    </div>
  )
}

const tabs = [
  { to: '/', label: 'Files', icon: Folder },
  { to: '/shared', label: 'Shared', icon: Users },
  { to: '/trash', label: 'Trash', icon: Trash2 },
  { to: '/devices', label: 'Devices', icon: MonitorSmartphone },
  { to: '/settings', label: 'Settings', icon: Settings2 },
]

/** The same five links as a sidebar list (desktop) or a bottom tab bar (phone). */
function Nav({ bar }: { bar?: boolean }) {
  const inFolder = useLocation().pathname.startsWith('/f/')
  return (
    <nav
      aria-label="Main"
      className={
        bar
          ? 'fixed inset-x-0 bottom-0 z-20 flex border-t border-gray-200 bg-white pb-[env(safe-area-inset-bottom)] md:hidden dark:border-gray-800 dark:bg-gray-950'
          : 'hidden flex-col gap-0.5 md:flex'
      }
    >
      {tabs.map(({ to, label, icon: Icon }) => (
        <NavLink
          key={to}
          to={to}
          end={to === '/'}
          className={({ isActive }) =>
            twMerge(
              'flex items-center text-sm font-medium transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset',
              bar
                ? 'min-h-14 flex-1 flex-col justify-center gap-1 text-xs'
                : 'h-9 gap-3 rounded-lg px-3',
              isActive || (to === '/' && inFolder)
                ? 'bg-secondary text-secondary-foreground [&_svg]:text-blue-600 dark:[&_svg]:text-blue-400'
                : 'text-gray-600 hover:bg-accent dark:text-gray-400',
            )
          }
        >
          <Icon aria-hidden="true" className="size-[18px]" />
          {label}
        </NavLink>
      ))}
    </nav>
  )
}

function useDesktop() {
  const mq = '(min-width: 768px)'
  return useSyncExternalStore(
    (cb) => {
      const m = matchMedia(mq)
      m.addEventListener('change', cb)
      return () => m.removeEventListener('change', cb)
    },
    () => matchMedia(mq).matches,
  )
}

function Shell() {
  const [signingOut, setSigningOut] = useState(false)
  const desktop = useDesktop()
  useEffect(() => startLive(), [])
  const out = () => {
    setSigningOut(true)
    signOut()
  }
  return (
    <div className="min-h-dvh md:grid md:grid-cols-[232px_1fr]">
      <aside className="sticky top-0 hidden h-dvh flex-col gap-6 border-r border-gray-200 bg-gray-50 p-4 md:flex dark:border-gray-800 dark:bg-gray-900">
        <Wordmark className="px-2 pt-1" />
        <Nav />
        <div className="mt-auto flex flex-col gap-4">
          <StorageMeter />
          <div className="flex items-center justify-between gap-2 border-t border-gray-200 pt-4 dark:border-gray-800">
            {desktop && <LiveIndicator />}
            <Button
              variant="ghost"
              size="sm"
              className="-mr-2"
              disabled={signingOut}
              onClick={out}
            >
              <LogOut aria-hidden="true" />
              Sign out
            </Button>
          </div>
        </div>
      </aside>
      <header className="sticky top-0 z-20 flex h-14 items-center justify-between border-b border-gray-200 bg-white px-4 md:hidden dark:border-gray-800 dark:bg-gray-950">
        <Wordmark />
        <div className="flex items-center gap-1">
          {!desktop && <LiveIndicator />}
          <Button
            variant="ghost"
            size="icon"
            aria-label="Sign out"
            title="Sign out"
            disabled={signingOut}
            onClick={out}
          >
            <LogOut aria-hidden="true" />
          </Button>
        </div>
      </header>
      <main className="min-w-0 px-4 py-6 pb-24 md:px-8 md:py-8 md:pb-8">
        <AddPasskeyPrompt />
        <Outlet />
      </main>
      <Nav bar />
    </div>
  )
}

// Keyed by folder so selection and focus reset when navigating.
function FolderRoute() {
  const { folderId = '' } = useParams()
  return <Files key={folderId} />
}

export default function App() {
  return (
    <BrowserRouter>
      <Routes>
        <Route element={<RequireGuest />}>
          <Route path="/login" element={<Login />} />
          <Route path="/signup" element={<Signup />} />
        </Route>
        <Route element={<RequireAuth />}>
          <Route path="/link-device" element={<LinkDevice />} />
          <Route element={<Shell />}>
            <Route index element={<FolderRoute />} />
            <Route path="/f/:folderId" element={<FolderRoute />} />
            <Route path="/trash" element={<Trash />} />
            <Route path="/devices" element={<Devices />} />
            <Route path="/shared" element={<Shared />} />
            <Route path="/settings" element={<Settings />} />
          </Route>
        </Route>
        <Route path="*" element={<Navigate to="/" replace />} />
      </Routes>
    </BrowserRouter>
  )
}
