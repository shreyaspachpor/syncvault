import { timestampDate, timestampFromDate } from '@bufbuild/protobuf/wkt'
import { useMutation, useQuery } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { errorText, links, queryClient } from '../api'
import type { FileInfo } from '../gen/syncvault/v1/files_pb'
import type { Link } from '../gen/syncvault/v1/link_pb'
import { ErrorText, Field, input, link, Modal, primary, secondary } from '../ui'

function describe(l: Link) {
  const parts = [l.hasPassword ? 'Password' : 'No password']
  if (l.expiresAt)
    parts.push(`expires ${timestampDate(l.expiresAt).toLocaleDateString()}`)
  parts.push(
    l.maxDownloads
      ? `${l.downloadCount} of ${l.maxDownloads} downloads`
      : `${l.downloadCount} downloads`,
  )
  return parts.join(' · ')
}

/** Create a public link (its URL is shown once), and list or revoke the item's links. */
export default function LinkDialog({
  file,
  onClose,
}: {
  file: FileInfo
  onClose: () => void
}) {
  const [password, setPassword] = useState('')
  const [expires, setExpires] = useState('')
  const [maxDownloads, setMaxDownloads] = useState('')
  const [url, setUrl] = useState('')
  const [copied, setCopied] = useState(false)

  const list = useQuery({
    queryKey: ['links', file.id],
    queryFn: () => links.listLinks({ fileId: file.id }),
  })
  const refresh = () =>
    queryClient.invalidateQueries({ queryKey: ['links', file.id] })
  const create = useMutation({
    mutationFn: () =>
      links.createLink({
        fileId: file.id,
        password,
        // The link works until the end of the chosen day.
        expiresAt: expires
          ? timestampFromDate(new Date(`${expires}T23:59:59`))
          : undefined,
        maxDownloads: BigInt(maxDownloads || 0),
        idempotencyKey: crypto.randomUUID(),
      }),
    onSuccess: (res) => {
      setUrl(`${location.origin}${res.urlPath}`)
      setCopied(false)
      setPassword('')
      refresh()
    },
  })
  const revoke = useMutation({
    mutationFn: (linkId: string) => links.revokeLink({ linkId }),
    onSuccess: refresh,
  })

  function submit(e: FormEvent) {
    e.preventDefault()
    create.mutate()
  }

  const active = list.data?.links.filter((l) => !l.revoked) ?? []
  const err = create.error ?? revoke.error ?? list.error
  return (
    <Modal open onClose={onClose} title={`Get link to ${file.name}`}>
      {url ? (
        <div className="mb-4 flex flex-col gap-2">
          <p className="text-sm">
            Anyone with this link can download {file.name}. Copy it now: it
            won’t be shown again.
          </p>
          <div className="flex gap-2">
            <input
              readOnly
              aria-label="Public link URL"
              className={input}
              value={url}
              onFocus={(e) => e.target.select()}
            />
            <button
              className={primary}
              onClick={() =>
                navigator.clipboard.writeText(url).then(() => setCopied(true))
              }
            >
              {copied ? 'Copied' : 'Copy'}
            </button>
          </div>
          <button className={`${link} self-start`} onClick={() => setUrl('')}>
            Create another link
          </button>
        </div>
      ) : (
        <form onSubmit={submit} className="mb-4 flex flex-col gap-3">
          <Field
            label="Password (optional)"
            type="password"
            autoComplete="new-password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
          <Field
            label="Expires on (optional)"
            type="date"
            min={new Date().toISOString().slice(0, 10)}
            value={expires}
            onChange={(e) => setExpires(e.target.value)}
          />
          <Field
            label="Download limit (optional)"
            type="number"
            min={1}
            inputMode="numeric"
            value={maxDownloads}
            onChange={(e) => setMaxDownloads(e.target.value)}
          />
          <button
            type="submit"
            className={`${primary} self-start`}
            disabled={create.isPending}
          >
            Create link
          </button>
        </form>
      )}

      {active.length > 0 && (
        <section aria-label="Active links">
          <h3 className="mb-2 text-sm font-semibold">Active links</h3>
          <ul className="mb-3 divide-y divide-gray-200 rounded-md border border-gray-200 dark:divide-gray-800 dark:border-gray-800">
            {active.map((l) => (
              <li
                key={l.id}
                className="flex items-center gap-2 p-2 text-sm"
                aria-label={`Link created ${l.createdAt ? timestampDate(l.createdAt).toLocaleString() : ''}`}
              >
                <span className="flex-1">{describe(l)}</span>
                <button
                  className={link}
                  disabled={revoke.isPending}
                  onClick={() => revoke.mutate(l.id)}
                >
                  Revoke
                </button>
              </li>
            ))}
          </ul>
        </section>
      )}
      <ErrorText>{err && errorText(err)}</ErrorText>
      <div className="flex justify-end">
        <button className={secondary} onClick={onClose}>
          Done
        </button>
      </div>
    </Modal>
  )
}
