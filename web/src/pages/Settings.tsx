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
import { danger, ErrorText, Field, primary, secondary } from '../ui'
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
        <button type="submit" className={primary} disabled={m.isPending}>
          Save
        </button>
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
      <button className={`${danger} self-start`} onClick={() => setOpen(true)}>
        Delete account…
      </button>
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
        <button
          type="submit"
          className={danger}
          disabled={m.isPending || !password}
        >
          Delete my account
        </button>
        {passkeysSupported && (
          <button
            type="button"
            className={secondary}
            disabled={m.isPending}
            onClick={() => m.mutate(true)}
          >
            Confirm with a passkey instead
          </button>
        )}
        <button
          type="button"
          className={secondary}
          onClick={() => setOpen(false)}
        >
          Cancel
        </button>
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
            <button
              className={secondary}
              disabled={passkey.isPending}
              onClick={() => passkey.mutate()}
            >
              {passkey.isPending ? 'Waiting for passkey…' : 'Add a passkey'}
            </button>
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
