import { useMutation, useQuery } from '@tanstack/react-query'
import { Monitor, Moon, Sun } from 'lucide-react'
import { useState, type FormEvent, type ReactNode } from 'react'
import {
  account,
  addPasskey,
  auth,
  clearSession,
  errorText,
  getPasskey,
  passkeysSupported,
  useDemo,
} from '../api'
import { fmtBytes } from '../format'
import { Button } from '../components/button'
import { Blocks, PageHeader, SuccessTick } from '../components/feedback'
import { Skeleton } from '../components/list'
import { SegmentedGroup, SegmentRadio } from '../components/segmented'
import { ErrorText, Field } from '../ui'
import Encryption from './Encryption'

/** A settings section: heading (and a line about it) on the left, the controls on the right; stacked on a phone. */
function Section({
  id,
  title,
  description,
  children,
}: {
  id: string
  title: string
  description?: ReactNode
  children: ReactNode
}) {
  return (
    <section
      aria-labelledby={id}
      className="grid gap-4 py-8 first:pt-0 md:grid-cols-[14rem_minmax(0,1fr)] md:gap-10"
    >
      <div>
        <h2 id={id} className="text-base font-semibold">
          {title}
        </h2>
        {description && (
          <p className="mt-1 text-[13px] text-gray-500">{description}</p>
        )}
      </div>
      <div className="flex max-w-xl flex-col gap-4">{children}</div>
    </section>
  )
}

const saved =
  'flex items-center gap-1.5 text-sm text-gray-700 dark:text-gray-300'
const tick = 'shrink-0 text-blue-600 dark:text-blue-400'

function Storage() {
  const q = useQuery({
    queryKey: ['usage'],
    queryFn: () => account.getUsage({}),
  })
  if (q.error)
    return (
      <div className="-my-2">
        <ErrorText>{errorText(q.error)}</ErrorText>
      </div>
    )
  if (!q.data)
    return (
      <div aria-busy="true" className="flex flex-col gap-3">
        <Skeleton className="h-5 w-40" />
        <Skeleton className="h-4 w-full" />
        <Skeleton className="h-16 w-full" />
      </div>
    )
  const { usedBytes, quotaBytes, logicalBytes, uniqueBytes } = q.data
  const used = Number(usedBytes)
  const quota = Number(quotaBytes)
  const dedup = Number(logicalBytes - uniqueBytes)
  const compression = Math.max(0, Number(uniqueBytes - usedBytes))
  return (
    <>
      <div className="flex flex-col gap-2.5">
        <p className="text-sm tabular-nums">
          {fmtBytes(used)} of {fmtBytes(quota)} used
        </p>
        <Blocks
          label="Storage used"
          value={used}
          max={quota || 1}
          className="gap-1 text-primary *:size-4 dark:text-marigold"
        />
      </div>
      <dl className="grid grid-cols-[1fr_auto] gap-x-6 gap-y-2 text-sm tabular-nums sm:grid-cols-[auto_auto] sm:justify-start">
        <dt className="text-gray-500">Your files</dt>
        <dd className="text-right">{fmtBytes(Number(logicalBytes))}</dd>
        <dt className="text-gray-500">Saved by skipping duplicates</dt>
        <dd className="text-right">{fmtBytes(Math.max(0, dedup))}</dd>
        <dt className="text-gray-500">Saved by compression</dt>
        <dd className="text-right">{fmtBytes(compression)}</dd>
      </dl>
    </>
  )
}

const themes = [
  ['', 'Automatic', Monitor],
  ['light', 'Light', Sun],
  ['dark', 'Dark', Moon],
] as const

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
    <SegmentedGroup label="Theme" className="self-start">
      {themes.map(([value, label, Icon]) => (
        <SegmentRadio
          key={value}
          name="theme"
          checked={theme === value}
          onChange={() => choose(value)}
        >
          <Icon aria-hidden="true" />
          {label}
        </SegmentRadio>
      ))}
    </SegmentedGroup>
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
      <div className="-my-2">
        <ErrorText>{m.error && errorText(m.error)}</ErrorText>
      </div>
      <div className="flex items-center gap-3">
        <Button type="submit" pending={m.isPending}>
          Save
        </Button>
        {m.isSuccess && (
          <span role="status" className={saved}>
            <SuccessTick className={tick} />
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
        variant="outline"
        className="self-start border-red-600/40 text-red-700 hover:bg-red-600/10 hover:text-red-700 dark:border-red-400/40 dark:text-red-400 dark:hover:text-red-400"
        onClick={() => setOpen(true)}
      >
        Delete account…
      </Button>
    )
  return (
    <form onSubmit={submit} className="flex flex-col gap-3">
      <p className="text-sm font-medium text-red-700 dark:text-red-400">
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
      <div className="-my-2">
        <ErrorText>{m.error && errorText(m.error)}</ErrorText>
      </div>
      <div className="flex flex-wrap gap-2">
        <Button
          type="submit"
          variant="destructive"
          pending={m.isPending}
          disabled={!password}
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
  const demo = useDemo()
  const passkey = useMutation({ mutationFn: addPasskey })
  return (
    <div>
      <PageHeader title="Settings" />
      <div className="divide-y divide-gray-200 dark:divide-gray-800">
        <Section id="storage" title="Storage">
          <Storage />
        </Section>
        <Section
          id="appearance"
          title="Appearance"
          description="Automatic follows your device. Saved in this browser."
        >
          <Appearance />
        </Section>
        {/* Account changes: the demo refuses them all. */}
        {!demo && (
          <>
            <Section id="profile" title="Profile">
              <Profile />
            </Section>
            {passkeysSupported && (
              <Section
                id="passkeys"
                title="Passkeys"
                description="Sign in with your fingerprint, face or device PIN."
              >
                <div className="flex items-center gap-3">
                  <Button
                    variant="outline"
                    disabled={passkey.isPending}
                    onClick={() => passkey.mutate()}
                  >
                    {passkey.isPending
                      ? 'Waiting for passkey…'
                      : 'Add a passkey'}
                  </Button>
                  {passkey.isSuccess && (
                    <span role="status" className={saved}>
                      <SuccessTick className={tick} />
                      Passkey added.
                    </span>
                  )}
                </div>
                <div className="-my-2">
                  <ErrorText>
                    {passkey.error && errorText(passkey.error)}
                  </ErrorText>
                </div>
              </Section>
            )}
            <Section id="encryption" title="Encryption">
              <Encryption />
            </Section>
            <Section id="danger-zone" title="Delete account">
              <DeleteAccount />
            </Section>
          </>
        )}
      </div>
    </div>
  )
}
