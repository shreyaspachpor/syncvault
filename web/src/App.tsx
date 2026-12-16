import { useMutation } from '@tanstack/react-query'
import { useEffect, useState } from 'react'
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
import { btn, ErrorText, primary, secondary } from './ui'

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
        className="mb-4 text-sm text-green-700 dark:text-green-400"
      >
        Passkey added. Next time, sign in with your fingerprint, face or PIN.
      </p>
    )
  if (!show) return null
  return (
    <section
      aria-labelledby="passkey-prompt"
      className="mb-6 flex flex-col gap-3 rounded-lg border border-blue-200 bg-blue-50 p-4 dark:border-blue-900 dark:bg-blue-950"
    >
      <h2 id="passkey-prompt" className="font-semibold">
        Sign in faster with a passkey
      </h2>
      <p className="text-sm">
        Use your fingerprint, face or device PIN instead of a password.
      </p>
      <ErrorText>{m.error && errorText(m.error)}</ErrorText>
      <div className="flex flex-wrap gap-2">
        <button
          className={primary}
          disabled={m.isPending}
          onClick={() => m.mutate()}
        >
          {m.isPending ? 'Waiting for passkey…' : 'Add a passkey'}
        </button>
        <button
          className={secondary}
          onClick={() => {
            localStorage.setItem('sv.passkey_prompt_dismissed', '1')
            sessionStorage.removeItem('sv.offer_passkey')
            setShow(false)
          }}
        >
          Not now
        </button>
      </div>
    </section>
  )
}

const navLink = ({ isActive }: { isActive: boolean }) =>
  `${btn} px-3 ${isActive ? 'bg-gray-200 dark:bg-gray-800' : 'hover:bg-gray-100 dark:hover:bg-gray-900'}`

function LiveIndicator() {
  const status = useLiveStatus()
  const live = status === 'live'
  return (
    <span
      aria-live="polite"
      className="flex items-center gap-1.5 text-xs text-gray-600 dark:text-gray-400"
    >
      <span
        aria-hidden="true"
        className={`h-2 w-2 rounded-full ${live ? 'bg-green-500' : 'bg-amber-500'}`}
      />
      {live
        ? 'Live'
        : status === 'connecting'
          ? 'Connecting…'
          : 'Reconnecting…'}
    </span>
  )
}

function Shell() {
  const [signingOut, setSigningOut] = useState(false)
  useEffect(() => startLive(), [])
  const inFolder = useLocation().pathname.startsWith('/f/')
  return (
    <div className="min-h-screen">
      <header className="flex flex-wrap items-center gap-2 border-b border-gray-200 px-4 py-3 dark:border-gray-800">
        <span className="mr-auto text-lg font-bold">SyncVault</span>
        <LiveIndicator />
        <nav aria-label="Main" className="flex gap-1">
          <NavLink
            to="/"
            end
            className={({ isActive }) =>
              navLink({ isActive: isActive || inFolder })
            }
          >
            Files
          </NavLink>
          <NavLink to="/shared" className={navLink}>
            Shared
          </NavLink>
          <NavLink to="/trash" className={navLink}>
            Trash
          </NavLink>
          <NavLink to="/devices" className={navLink}>
            Devices
          </NavLink>
          <NavLink to="/settings" className={navLink}>
            Settings
          </NavLink>
        </nav>
        <button
          className={secondary}
          disabled={signingOut}
          onClick={() => {
            setSigningOut(true)
            signOut()
          }}
        >
          Sign out
        </button>
      </header>
      <main className="mx-auto max-w-5xl p-4">
        <AddPasskeyPrompt />
        <Outlet />
      </main>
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
