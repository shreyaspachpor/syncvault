import { useMutation, useQuery } from '@tanstack/react-query'
import {
  lazy,
  Suspense,
  useEffect,
  useState,
  useSyncExternalStore,
} from 'react'
import {
  Folder,
  KeyRound,
  LogOut,
  MonitorSmartphone,
  Settings2,
  Trash2,
  Users,
} from 'lucide-react'
import { MotionConfig, motion } from 'motion/react'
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
  leaveDemo,
  passkeysSupported,
  signOut,
  useDemo,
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
import { Blocks, SuccessTick } from './components/feedback'
import { Wordmark } from './components/wordmark'
import { fmtBytes } from './format'
import { ErrorText } from './ui'

const Home = lazy(() => import('./pages/Home'))

function Loading() {
  return (
    <p role="status" className="p-6 text-sm text-gray-500">
      Loading…
    </p>
  )
}

function RequireAuth() {
  const session = useSession()
  const { status } = session
  const location = useLocation()
  // Signing out or being revoked goes to /login; only a fresh visitor sees the home page.
  const [hadSession, setHadSession] = useState(false)
  if (status === 'signedIn' && !hadSession) setHadSession(true)
  if (status === 'loading') return <Loading />
  // Approving a device is a change, so the demo has no page for it.
  if (session.status === 'signedIn')
    return session.demo && location.pathname === '/link-device' ? (
      <Navigate to="/" replace />
    ) : (
      <Outlet />
    )
  if (session.status === 'signedOut' && session.to)
    return <Navigate to={session.to} replace />
  if (location.pathname === '/' && !hadSession)
    return <Navigate to="/home" replace />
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
      className="mb-6 flex flex-col gap-3 rounded-xl border border-gray-200 p-4 sm:flex-row sm:items-center dark:border-gray-800"
    >
      <KeyRound
        aria-hidden="true"
        className="hidden size-5 shrink-0 text-primary sm:block dark:text-blue-300"
      />
      <div className="flex-1">
        <h2 id="passkey-prompt" className="font-display font-semibold">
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
      className="flex items-center gap-2 text-[13px] text-sidebar-muted"
    >
      <span
        aria-hidden="true"
        className={`size-2 rounded-full ${live ? 'bg-green-400' : 'bg-marigold'}`}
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
    <div className="flex flex-col gap-2 px-2">
      <p className="text-[13px] font-semibold">Storage</p>
      <Blocks
        label="Storage used"
        value={used}
        max={quota || 1}
        count={30}
        className="grid grid-cols-10 text-marigold *:aspect-square *:size-auto [&>.opacity-20]:bg-white"
      />
      <p className="text-[13px] text-sidebar-muted tabular-nums">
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
    // layoutRoot: the bar is fixed, so page scroll must not count as the marker moving.
    <motion.nav
      layoutRoot={bar}
      aria-label="Main"
      className={
        bar
          ? 'fixed inset-x-0 bottom-0 z-20 flex border-t border-gray-200 bg-white pb-[env(safe-area-inset-bottom)] md:hidden dark:border-gray-800 dark:bg-gray-950'
          : 'hidden flex-col gap-0.5 md:flex'
      }
    >
      {tabs.map(({ to, label, icon: Icon }) => {
        const here = to === '/' && inFolder
        return (
          <NavLink
            key={to}
            to={to}
            end={to === '/'}
            className={({ isActive }) =>
              twMerge(
                'relative flex items-center text-sm font-medium transition-colors outline-none focus-visible:ring-2 focus-visible:ring-inset',
                bar
                  ? 'min-h-14 flex-1 flex-col justify-center gap-1 text-xs focus-visible:ring-ring'
                  : 'h-9 gap-3 rounded-lg px-3 focus-visible:ring-marigold',
                isActive || here
                  ? bar
                    ? 'font-semibold text-primary dark:text-blue-300'
                    : 'bg-white/10 text-white'
                  : bar
                    ? 'text-gray-600 hover:bg-accent dark:text-gray-400'
                    : 'text-sidebar-muted hover:bg-sidebar-hover hover:text-white',
              )
            }
          >
            {({ isActive }) => (
              <>
                {(isActive || here) && (
                  <motion.span
                    aria-hidden="true"
                    layoutId={bar ? 'nav-tab' : 'nav-side'}
                    transition={{ duration: 0.22, ease: 'easeOut' }}
                    className={`absolute rounded-full bg-marigold ${bar ? 'inset-x-4 top-0 h-[3px]' : 'inset-y-0 left-0 w-[3px]'}`}
                  />
                )}
                <Icon aria-hidden="true" className="size-[18px]" />
                {label}
              </>
            )}
          </NavLink>
        )
      })}
    </motion.nav>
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

function DemoBar() {
  return (
    <div className="-mx-4 -mt-6 mb-6 flex items-center justify-between gap-3 bg-marigold px-4 py-2 text-on-tile md:-mx-8 md:-mt-8 md:px-8">
      <p className="text-[13px] font-medium sm:text-sm">
        You are looking around a demo. Nothing here can be changed.
      </p>
      <Button
        size="sm"
        className="bg-on-tile text-white hover:bg-on-tile/85 focus-visible:outline-on-tile"
        onClick={() => leaveDemo('/signup')}
      >
        Create an account
      </Button>
    </div>
  )
}

function Shell() {
  const demo = useDemo()
  const signOutLabel = demo ? 'Leave demo' : 'Sign out'
  const [signingOut, setSigningOut] = useState(false)
  const desktop = useDesktop()
  useEffect(() => startLive(), [])
  const out = () => {
    if (demo) return leaveDemo('/home')
    setSigningOut(true)
    signOut()
  }
  return (
    <div className="min-h-dvh md:grid md:grid-cols-[232px_1fr]">
      <motion.aside
        layoutRoot
        className="sticky top-0 hidden h-dvh flex-col gap-6 bg-sidebar p-4 text-white md:flex"
      >
        <Wordmark onPine className="px-2 pt-1" />
        <Nav />
        <div className="mt-auto flex flex-col gap-4">
          <StorageMeter />
          <div className="flex items-center justify-between gap-2 border-t border-white/10 px-2 pt-4">
            {desktop && <LiveIndicator />}
            <Button
              variant="ghost"
              size="sm"
              className="-mr-2 ml-auto hover:bg-sidebar-hover hover:text-white focus-visible:outline-marigold"
              disabled={signingOut}
              onClick={out}
            >
              <LogOut aria-hidden="true" />
              {signOutLabel}
            </Button>
          </div>
        </div>
      </motion.aside>
      <header className="sticky top-0 z-20 flex h-14 items-center justify-between bg-sidebar px-4 text-white md:hidden">
        <Wordmark onPine />
        <div className="flex items-center gap-1">
          {!desktop && <LiveIndicator />}
          <Button
            variant="ghost"
            size="icon"
            className="hover:bg-sidebar-hover hover:text-white focus-visible:outline-marigold"
            aria-label={signOutLabel}
            title={signOutLabel}
            disabled={signingOut}
            onClick={out}
          >
            <LogOut aria-hidden="true" />
          </Button>
        </div>
      </header>
      <main className="min-w-0 px-4 py-6 pb-24 md:px-8 md:py-8 md:pb-8">
        {demo ? <DemoBar /> : <AddPasskeyPrompt />}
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
    <MotionConfig reducedMotion="user">
      <BrowserRouter>
        <Routes>
          <Route element={<RequireGuest />}>
            <Route path="/login" element={<Login />} />
            <Route path="/signup" element={<Signup />} />
            <Route
              path="/home"
              element={
                <Suspense fallback={<Loading />}>
                  <Home />
                </Suspense>
              }
            />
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
    </MotionConfig>
  )
}
