import { timestampDate } from '@bufbuild/protobuf/wkt'
import { useMutation, useQuery } from '@tanstack/react-query'
import { useRef, useState, type FormEvent } from 'react'
import { clearSession, devices, errorText, queryClient } from '../api'
import type { Device } from '../gen/syncvault/v1/device_pb'
import { danger, ErrorText, input, link, primary, secondary } from '../ui'

const platforms: Record<string, string> = {
  web: 'Web browser',
  windows: 'Windows',
  macos: 'macOS',
  linux: 'Linux',
  android: 'Android',
  ios: 'iOS',
}

const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' })
const units = [
  ['year', 31_536_000],
  ['month', 2_592_000],
  ['day', 86_400],
  ['hour', 3_600],
  ['minute', 60],
] as const
function ago(d: Date) {
  const s = (d.getTime() - Date.now()) / 1000
  for (const [unit, sec] of units)
    if (Math.abs(s) >= sec) return rtf.format(Math.round(s / sec), unit)
  return 'just now'
}

export default function Devices() {
  const list = useQuery({
    queryKey: ['devices'],
    queryFn: async () => (await devices.listDevices({})).devices,
  })
  const [editing, setEditing] = useState<{ id: string; name: string } | null>(
    null,
  )
  const [target, setTarget] = useState<Device | null>(null)
  const dialog = useRef<HTMLDialogElement>(null)

  const rename = useMutation({
    mutationFn: (v: { id: string; name: string }) =>
      devices.renameDevice({ deviceId: v.id, name: v.name.trim() }),
    onSuccess: () => {
      setEditing(null)
      queryClient.invalidateQueries({ queryKey: ['devices'] })
    },
  })
  const revoke = useMutation({
    mutationFn: (d: Device) => devices.revokeDevice({ deviceId: d.id }),
    onSuccess: (_, d) => {
      dialog.current?.close()
      if (d.current) return clearSession(true)
      queryClient.invalidateQueries({ queryKey: ['devices'] })
    },
  })

  function save(e: FormEvent) {
    e.preventDefault()
    if (editing) rename.mutate(editing)
  }

  return (
    <>
      <h1 className="mb-4 text-2xl font-bold">Devices</h1>
      {list.isPending && <p role="status">Loading devices…</p>}
      <ErrorText>
        {(list.error && errorText(list.error)) ||
          (rename.error && errorText(rename.error))}
      </ErrorText>
      <ul className="divide-y divide-gray-200 rounded-lg border border-gray-200 dark:divide-gray-800 dark:border-gray-800">
        {list.data?.map((d) => (
          <li key={d.id} className="flex flex-wrap items-center gap-3 p-4">
            {editing?.id === d.id ? (
              <form onSubmit={save} className="flex flex-1 flex-wrap gap-2">
                <label className="sr-only" htmlFor={`name-${d.id}`}>
                  Device name
                </label>
                <input
                  id={`name-${d.id}`}
                  className={`${input} min-w-40 flex-1`}
                  required
                  maxLength={100}
                  autoFocus
                  value={editing.name}
                  onChange={(e) =>
                    setEditing({ id: d.id, name: e.target.value })
                  }
                />
                <button
                  type="submit"
                  className={primary}
                  disabled={rename.isPending}
                >
                  {rename.isPending ? 'Saving…' : 'Save'}
                </button>
                <button
                  type="button"
                  className={secondary}
                  onClick={() => setEditing(null)}
                >
                  Cancel
                </button>
              </form>
            ) : (
              <>
                <div className="min-w-0 flex-1">
                  <p className="font-medium">
                    {d.name}
                    {d.current && (
                      <span className="ml-2 rounded-full bg-blue-100 px-2 py-0.5 text-xs text-blue-800 dark:bg-blue-900 dark:text-blue-100">
                        This device
                      </span>
                    )}
                  </p>
                  <p className="text-sm text-gray-500">
                    {platforms[d.platform] ?? d.platform}
                    {d.lastSeenAt &&
                      ` · last seen ${ago(timestampDate(d.lastSeenAt))}`}
                  </p>
                </div>
                <button
                  className={link}
                  aria-label={`Rename ${d.name}`}
                  onClick={() => {
                    rename.reset()
                    setEditing({ id: d.id, name: d.name })
                  }}
                >
                  Rename
                </button>
                <button
                  className={`${link} text-red-700 dark:text-red-400`}
                  aria-label={`Revoke ${d.name}`}
                  onClick={() => {
                    revoke.reset()
                    setTarget(d)
                    dialog.current?.showModal()
                  }}
                >
                  Revoke
                </button>
              </>
            )}
          </li>
        ))}
      </ul>

      <dialog
        ref={dialog}
        aria-labelledby="revoke-title"
        onClose={() => setTarget(null)}
        className="m-auto max-w-sm rounded-xl border border-gray-200 bg-white p-6 text-gray-900 backdrop:bg-black/50 dark:border-gray-800 dark:bg-gray-950 dark:text-gray-100"
      >
        <h2 id="revoke-title" className="mb-2 text-lg font-semibold">
          Revoke {target?.name}?
        </h2>
        <p className="mb-2 text-sm">
          {target?.current
            ? 'This is the device you are using. You will be signed out.'
            : 'It will be signed out and must sign in again to sync.'}
        </p>
        <ErrorText>{revoke.error && errorText(revoke.error)}</ErrorText>
        <div className="mt-2 flex justify-end gap-2">
          <button className={secondary} onClick={() => dialog.current?.close()}>
            Cancel
          </button>
          <button
            className={danger}
            disabled={revoke.isPending}
            onClick={() => target && revoke.mutate(target)}
          >
            {revoke.isPending ? 'Revoking…' : 'Revoke device'}
          </button>
        </div>
      </dialog>
    </>
  )
}
