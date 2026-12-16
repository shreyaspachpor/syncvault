import { useMutation, useQuery } from '@tanstack/react-query'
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
import { ErrorText, Field, link, Modal, primary, secondary } from '../ui'

/** Plain-language statement shown wherever a recovery key is created. */
const LOSS =
  'If you lose both your passphrase and your recovery key, the files in your vaults cannot be recovered by anyone, including the server’s operator.'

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
        className="mb-2 rounded-md border border-gray-300 bg-gray-50 p-3 font-mono text-sm break-all select-all dark:border-gray-700 dark:bg-gray-900"
      >
        {recoveryKey}
      </p>
      <p className="mb-3 text-sm font-medium text-red-700 dark:text-red-400">
        {LOSS}
      </p>
      <div className="mb-3 flex gap-2">
        <button
          className={secondary}
          onClick={() =>
            navigator.clipboard
              ?.writeText(recoveryKey)
              .then(() => setCopied(true))
          }
        >
          {copied ? 'Copied' : 'Copy'}
        </button>
        <a
          className={secondary}
          download="syncvault-recovery-key.txt"
          href={`data:text/plain;charset=utf-8,${encodeURIComponent(`SyncVault recovery key\n${recoveryKey}\n`)}`}
        >
          Download
        </a>
      </div>
      <label className="mb-3 flex items-center gap-2 text-sm">
        <input
          type="checkbox"
          checked={saved}
          onChange={(e) => setSaved(e.target.checked)}
        />
        I have saved my recovery key
      </label>
      <div className="flex justify-end">
        <button className={primary} disabled={!saved} onClick={onDone}>
          Done
        </button>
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
      <p className="text-sm">
        Vaults are folders the server cannot read: files are encrypted in your
        browser or desktop app before they leave it. Choose a passphrase and you
        get a recovery key. {LOSS}
      </p>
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
        <ErrorText>{m.error && errorText(m.error)}</ErrorText>
        <div>
          <button type="submit" className={primary} disabled={m.isPending}>
            {m.isPending ? 'Setting up…' : 'Set up encryption'}
          </button>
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
      <ErrorText>{m.error && errorText(m.error)}</ErrorText>
      <div>
        <button type="submit" className={primary} disabled={m.isPending}>
          {m.isPending ? 'Unlocking…' : 'Unlock'}
        </button>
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
      <ErrorText>{m.error && errorText(m.error)}</ErrorText>
      <div className="flex items-center gap-3">
        <button type="submit" className={primary} disabled={m.isPending}>
          Change passphrase
        </button>
        {m.isSuccess && (
          <span role="status" className="text-sm text-green-700">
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
  if (keys.error) return <ErrorText>{errorText(keys.error)}</ErrorText>
  if (keys.isPending) return <p role="status">Loading…</p>
  if (!keys.data) return <Setup />
  if (!unlocked)
    return (
      <>
        <p className="text-sm">
          Encryption is set up. Unlock it in this browser tab to open your
          vaults.
        </p>
        <UnlockForm />
      </>
    )
  return (
    <>
      <p role="status" className="text-sm">
        Encryption is unlocked in this tab. It locks when you close the tab or
        sign out.
      </p>
      <div>
        <button className={secondary} onClick={lock}>
          Lock now
        </button>
      </div>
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
        <button className={secondary} onClick={onClose}>
          Close
        </button>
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
        <ErrorText>{m.error && errorText(m.error)}</ErrorText>
        <div className="flex justify-end gap-2">
          <button type="button" className={secondary} onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className={primary} disabled={m.isPending}>
            {m.isPending ? 'Creating…' : 'Create vault'}
          </button>
        </div>
      </form>
    </Modal>
  )
}
