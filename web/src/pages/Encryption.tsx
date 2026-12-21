import { useMutation, useQuery } from '@tanstack/react-query'
import { Copy, Download, Lock, LockOpen, TriangleAlert } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { Link } from 'react-router'
import { errorText, queryClient } from '../api'
import {
  changePassphrase,
  createVault,
  lock,
  myKeys,
  setupKeys,
  unlock,
} from '../crypto/keys'
import { useUnlocked } from '../crypto/useUnlocked'
import { Button, buttonVariants } from '../components/button'
import { Skeleton } from '../components/list'
import { SuccessTick } from '../components/feedback'
import { ErrorText, Field, link, Modal } from '../ui'

/** Plain-language statement shown wherever a recovery key is created. */
const LOSS =
  'If you lose both your passphrase and your recovery key, the files in your vaults cannot be recovered by anyone, including the server’s operator.'

/** The loss warning: visible (icon, tinted panel, bold) but in a calm voice. */
function Warning() {
  return (
    <p className="flex gap-2.5 rounded-lg border border-red-600/30 bg-red-600/5 p-3 text-sm font-medium text-red-700 dark:border-red-400/30 dark:bg-red-400/5 dark:text-red-400">
      <TriangleAlert aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
      <span>{LOSS}</span>
    </p>
  )
}

function RecoveryKeyDialog({
  recoveryKey,
  onDone,
}: {
  recoveryKey: string
  onDone: () => void
}) {
  const [saved, setSaved] = useState(false)
  const [copied, setCopied] = useState(false)
  return (
    <Modal open onClose={() => {}} title="Save your recovery key">
      <p className="mb-2 text-sm">
        This is your recovery key. It is shown <strong>once</strong> and is not
        stored anywhere else. Write it down or save it in a password manager.
      </p>
      <p
        data-testid="recovery-key"
        className="mb-3 rounded-lg border border-gray-300 bg-gray-50 p-3 font-mono text-[15px] leading-6 break-all select-all dark:border-gray-700 dark:bg-gray-900"
      >
        {recoveryKey}
      </p>
      <div className="mb-3">
        <Warning />
      </div>
      <div className="mb-4 flex gap-2">
        <Button
          variant="outline"
          onClick={() =>
            navigator.clipboard
              ?.writeText(recoveryKey)
              .then(() => setCopied(true))
          }
        >
          {copied ? <SuccessTick /> : <Copy />}
          {copied ? 'Copied' : 'Copy'}
        </Button>
        <a
          className={buttonVariants({ variant: 'outline' })}
          download="syncvault-recovery-key.txt"
          href={`data:text/plain;charset=utf-8,${encodeURIComponent(`SyncVault recovery key\n${recoveryKey}\n`)}`}
        >
          <Download aria-hidden="true" />
          Download
        </a>
      </div>
      <label className="mb-4 flex items-center gap-2 text-sm">
        <input
          type="checkbox"
          checked={saved}
          onChange={(e) => setSaved(e.target.checked)}
        />
        I have saved my recovery key
      </label>
      <div className="flex justify-end">
        <Button disabled={!saved} onClick={onDone}>
          Done
        </Button>
      </div>
    </Modal>
  )
}

function Setup() {
  const [pass, setPass] = useState('')
  const [again, setAgain] = useState('')
  const [recovery, setRecovery] = useState('')
  const m = useMutation({
    mutationFn: async () => {
      if (pass !== again) throw new Error('The passphrases differ.')
      return setupKeys(pass)
    },
    onSuccess: (key) => {
      setRecovery(key)
      setPass('')
      setAgain('')
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    m.mutate()
  }
  return (
    <>
      <p className="text-sm text-gray-600 dark:text-gray-300">
        Vaults are folders the server cannot read: files are encrypted in your
        browser or desktop app before they leave it. Choose a passphrase and you
        get a recovery key.
      </p>
      <Warning />
      <form onSubmit={submit} className="flex flex-col gap-3">
        <Field
          label="Passphrase"
          type="password"
          autoComplete="new-password"
          required
          minLength={8}
          value={pass}
          onChange={(e) => setPass(e.target.value)}
        />
        <Field
          label="Repeat passphrase"
          type="password"
          autoComplete="new-password"
          required
          value={again}
          onChange={(e) => setAgain(e.target.value)}
        />
        <div className="-my-2">
          <ErrorText>{m.error && errorText(m.error)}</ErrorText>
        </div>
        <div>
          <Button type="submit" pending={m.isPending}>
            Set up encryption
          </Button>
        </div>
      </form>
      {recovery && (
        <RecoveryKeyDialog
          recoveryKey={recovery}
          onDone={() => {
            setRecovery('')
            queryClient.invalidateQueries({ queryKey: ['keys'] })
          }}
        />
      )}
    </>
  )
}

/** Passphrase or recovery key. After a recovery it asks for a new passphrase. */
export function UnlockForm({ onDone }: { onDone?: () => void }) {
  const [secret, setSecret] = useState('')
  const [recovered, setRecovered] = useState(false)
  const m = useMutation({
    mutationFn: () => unlock(secret.trim()),
    onSuccess: (viaRecovery) => {
      setSecret('')
      if (viaRecovery) setRecovered(true)
      else onDone?.()
    },
  })
  if (recovered)
    return (
      <>
        <p className="text-sm">
          Unlocked with your recovery key. Choose a new passphrase so you don’t
          need it next time.
        </p>
        <NewPassphrase onDone={onDone} />
        {onDone && (
          <button className={link} onClick={onDone}>
            Skip for now
          </button>
        )}
      </>
    )
  function submit(e: FormEvent) {
    e.preventDefault()
    m.mutate()
  }
  return (
    <form onSubmit={submit} className="flex flex-col gap-3">
      <Field
        label="Passphrase or recovery key"
        type="password"
        autoComplete="current-password"
        required
        autoFocus
        value={secret}
        onChange={(e) => setSecret(e.target.value)}
      />
      <div className="-my-2">
        <ErrorText>{m.error && errorText(m.error)}</ErrorText>
      </div>
      <div>
        <Button type="submit" pending={m.isPending}>
          Unlock
        </Button>
      </div>
    </form>
  )
}

function NewPassphrase({ onDone }: { onDone?: () => void }) {
  const [pass, setPass] = useState('')
  const m = useMutation({
    mutationFn: () => changePassphrase(pass),
    onSuccess: () => {
      setPass('')
      onDone?.()
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    m.mutate()
  }
  return (
    <form onSubmit={submit} className="flex flex-col gap-3">
      <Field
        label="New passphrase"
        type="password"
        autoComplete="new-password"
        required
        minLength={8}
        value={pass}
        onChange={(e) => setPass(e.target.value)}
      />
      <div className="-my-2">
        <ErrorText>{m.error && errorText(m.error)}</ErrorText>
      </div>
      <div className="flex items-center gap-3">
        <Button type="submit" pending={m.isPending}>
          Change passphrase
        </Button>
        {m.isSuccess && (
          <span
            role="status"
            className="flex items-center gap-1.5 text-sm text-gray-700 dark:text-gray-300"
          >
            <SuccessTick className="shrink-0 text-blue-600 dark:text-blue-400" />
            Passphrase changed. Your recovery key still works.
          </span>
        )}
      </div>
    </form>
  )
}

/** The Settings card. */
export default function Encryption() {
  const unlocked = useUnlocked()
  const keys = useQuery({ queryKey: ['keys'], queryFn: myKeys })
  if (keys.error)
    return (
      <div className="-my-2">
        <ErrorText>{errorText(keys.error)}</ErrorText>
      </div>
    )
  if (keys.isPending)
    return (
      <div aria-busy="true" className="flex flex-col gap-3">
        <Skeleton className="h-4 w-3/4" />
        <Skeleton className="h-10 w-full" />
      </div>
    )
  if (!keys.data) return <Setup />
  if (!unlocked)
    return (
      <>
        <p className="flex items-start gap-2 text-sm">
          <Lock
            aria-hidden="true"
            className="mt-0.5 size-4 shrink-0 text-gray-500"
          />
          Encryption is set up. Unlock it in this browser tab to open your
          vaults.
        </p>
        <UnlockForm />
      </>
    )
  return (
    <>
      <p role="status" className="flex items-start gap-2 text-sm">
        <LockOpen
          aria-hidden="true"
          className="mt-0.5 size-4 shrink-0 text-blue-600 dark:text-blue-400"
        />
        Encryption is unlocked in this tab. It locks when you close the tab or
        sign out.
      </p>
      <div>
        <Button variant="outline" onClick={lock}>
          <Lock /> Lock now
        </Button>
      </div>
      <hr className="border-gray-200 dark:border-gray-800" />
      <NewPassphrase />
    </>
  )
}

/** A modal for places that need encryption unlocked first (opening a vault, creating one). */
export function UnlockDialog({ onClose }: { onClose: () => void }) {
  const keys = useQuery({ queryKey: ['keys'], queryFn: myKeys })
  return (
    <Modal open onClose={onClose} title="Unlock encryption">
      {keys.data === null ? (
        <p className="mb-3 text-sm">
          Encryption is not set up yet.{' '}
          <Link to="/settings" className={link}>
            Set it up in Settings
          </Link>
          .
        </p>
      ) : keys.isPending ? (
        <p role="status">Loading…</p>
      ) : (
        <UnlockForm onDone={onClose} />
      )}
      <div className="mt-3 flex justify-end">
        <Button variant="outline" onClick={onClose}>
          Close
        </Button>
      </div>
    </Modal>
  )
}

/** Creates a vault in the user's root; needs encryption unlocked. */
export function NewVaultDialog({ onClose }: { onClose: () => void }) {
  const [name, setName] = useState('')
  const unlocked = useUnlocked()
  const m = useMutation({
    mutationFn: () => createVault(name.trim()),
    onSuccess: () => {
      for (const key of ['shared', 'folder'])
        queryClient.invalidateQueries({ queryKey: [key] })
      onClose()
    },
  })
  if (!unlocked) return <UnlockDialog onClose={onClose} />
  function submit(e: FormEvent) {
    e.preventDefault()
    m.mutate()
  }
  return (
    <Modal open onClose={onClose} title="New vault">
      <p className="mb-3 text-sm">
        Everything inside a vault is encrypted before it is uploaded. The server
        never sees its contents. Vaults can’t have public links, and files can’t
        be moved in or out; upload them instead.
      </p>
      <form onSubmit={submit} className="flex flex-col gap-3">
        <Field
          label="Vault name"
          required
          autoFocus
          value={name}
          onChange={(e) => setName(e.target.value)}
        />
        <div className="-my-2">
          <ErrorText>{m.error && errorText(m.error)}</ErrorText>
        </div>
        <div className="flex justify-end gap-2">
          <Button type="button" variant="outline" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" pending={m.isPending}>
            Create vault
          </Button>
        </div>
      </form>
    </Modal>
  )
}
