import { useMutation, useQuery } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import {
  account,
  addPasskey,
  auth,
  clearSession,
  errorText,
  getPasskey,
  passkeysSupported,
} from '../api'
import { fmtBytes } from '../format'
import { Button } from '../components/button'
import { ErrorText, Field } from '../ui'
import Encryption from './Encryption'

const card =
  'mb-6 flex flex-col gap-3 rounded-lg border border-gray-200 p-4 dark:border-gray-800'

function Storage() {
  const q = useQuery({
    queryKey: ['usage'],
    queryFn: () => account.getUsage({}),
  })
  if (q.error) return <ErrorText>{errorText(q.error)}</ErrorText>
  if (!q.data) return <p role="status">Loading…</p>
  const { usedBytes, quotaBytes, logicalBytes, uniqueBytes } = q.data
  const used = Number(usedBytes)
  const quota = Number(quotaBytes)
  const dedup = Number(logicalBytes - uniqueBytes)
  const compression = Math.max(0, Number(uniqueBytes - usedBytes))
  return (
    <>
      <p className="text-sm">
        {fmtBytes(used)} of {fmtBytes(quota)} used
      </p>
      <progress
        aria-label="Storage used"
        className="h-2 w-full"
        max={quota || 1}
        value={Math.min(used, quota)}
      />
      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
        <dt className="text-gray-500">Your files</dt>
        <dd>{fmtBytes(Number(logicalBytes))}</dd>
        <dt className="text-gray-500">Saved by skipping duplicates</dt>
        <dd>{fmtBytes(Math.max(0, dedup))}</dd>
        <dt className="text-gray-500">Saved by compression</dt>
        <dd>{fmtBytes(compression)}</dd>
      </dl>
    </>
  )
}

const themes = [
  ['', 'Automatic'],
  ['light', 'Light'],
  ['dark', 'Dark'],
]

function applyTheme(t: string) {
  if (t) {
    document.documentElement.dataset.theme = t
    localStorage.setItem('sv.theme', t)
  } else {
    delete document.documentElement.dataset.theme
    localStorage.removeItem('sv.theme')
  }
}

function Appearance() {
  const [theme, setTheme] = useState(
    () => document.documentElement.dataset.theme ?? '',
  )
  function choose(t: string) {
    setTheme(t)
    applyTheme(t)
  }
  return (
    <fieldset className="flex flex-wrap gap-x-6 gap-y-2 text-sm">
      <legend className="mb-2">
        Automatic follows your device. Saved in this browser.
      </legend>
      {themes.map(([value, label]) => (
        <label key={value} className="flex items-center gap-2">
          <input
            type="radio"
            name="theme"
            checked={theme === value}
            onChange={() => choose(value)}
          />
          {label}
        </label>
      ))}
    </fieldset>
  )
}

function Profile() {
  const [name, setName] = useState('')
  const m = useMutation({
    mutationFn: () => account.updateProfile({ displayName: name.trim() }),
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    m.mutate()
  }
  return (
    <form onSubmit={submit} className="flex flex-col gap-3">
      <Field
        label="Display name"
        hint="Shown to people you share folders with."
        required
        maxLength={100}
        value={name}
        onChange={(e) => {
          setName(e.target.value)
          m.reset()
        }}
      />
      <ErrorText>{m.error && errorText(m.error)}</ErrorText>
      <div className="flex items-center gap-3">
        <Button type="submit" disabled={m.isPending}>
          Save
        </Button>
        {m.isSuccess && (
          <span role="status" className="text-sm text-green-700">
            Saved as {m.data.displayName}
          </span>
        )}
      </div>
    </form>
  )
}

function DeleteAccount() {
  const [open, setOpen] = useState(false)
  const [password, setPassword] = useState('')
  const m = useMutation({
    mutationFn: async (withPasskey: boolean) => {
      if (!withPasskey) return account.deleteAccount({ password })
      const begin = await auth.beginPasskeyLogin({})
      const passkeyCredentialJson = await getPasskey(begin.optionsJson)
      return account.deleteAccount({
        passkeyChallengeId: begin.challengeId,
        passkeyCredentialJson,
      })
    },
    onSuccess: () => clearSession(true),
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    m.mutate(false)
  }
  if (!open)
    return (
      <Button
        variant="destructive"
        className="self-start"
        onClick={() => setOpen(true)}
      >
        Delete account…
      </Button>
    )
  return (
    <form onSubmit={submit} className="flex flex-col gap-3">
      <p className="text-sm">
        This permanently deletes your files, the folders you share, your devices
        and your links. It can’t be undone.
      </p>
      <Field
        label="Current password"
        type="password"
        autoComplete="current-password"
        value={password}
        onChange={(e) => setPassword(e.target.value)}
      />
      <ErrorText>{m.error && errorText(m.error)}</ErrorText>
      <div className="flex flex-wrap gap-2">
        <Button
          type="submit"
          variant="destructive"
          disabled={m.isPending || !password}
        >
          Delete my account
        </Button>
        {passkeysSupported && (
          <Button
            type="button"
            variant="outline"
            disabled={m.isPending}
            onClick={() => m.mutate(true)}
          >
            Confirm with a passkey instead
          </Button>
        )}
        <Button type="button" variant="outline" onClick={() => setOpen(false)}>
          Cancel
        </Button>
      </div>
    </form>
  )
}

export default function Settings() {
  const passkey = useMutation({ mutationFn: addPasskey })
  return (
    <div className="max-w-xl">
      <h1 className="mb-4 text-2xl font-bold">Settings</h1>
      <section aria-labelledby="storage" className={card}>
        <h2 id="storage" className="font-semibold">
          Storage
        </h2>
        <Storage />
      </section>
      <section aria-labelledby="appearance" className={card}>
        <h2 id="appearance" className="font-semibold">
          Appearance
        </h2>
        <Appearance />
      </section>
      <section aria-labelledby="profile" className={card}>
        <h2 id="profile" className="font-semibold">
          Profile
        </h2>
        <Profile />
      </section>
      {passkeysSupported && (
        <section aria-labelledby="passkeys" className={card}>
          <h2 id="passkeys" className="font-semibold">
            Passkeys
          </h2>
          <p className="text-sm">
            Sign in with your fingerprint, face or device PIN.
          </p>
          <ErrorText>{passkey.error && errorText(passkey.error)}</ErrorText>
          <div className="flex items-center gap-3">
            <Button
              variant="outline"
              disabled={passkey.isPending}
              onClick={() => passkey.mutate()}
            >
              {passkey.isPending ? 'Waiting for passkey…' : 'Add a passkey'}
            </Button>
            {passkey.isSuccess && (
              <span role="status" className="text-sm text-green-700">
                Passkey added.
              </span>
            )}
          </div>
        </section>
      )}
      <section aria-labelledby="encryption" className={card}>
        <h2 id="encryption" className="font-semibold">
          Encryption
        </h2>
        <Encryption />
      </section>
      <section aria-labelledby="danger-zone" className={card}>
        <h2 id="danger-zone" className="font-semibold">
          Delete account
        </h2>
        <DeleteAccount />
      </section>
    </div>
  )
}
