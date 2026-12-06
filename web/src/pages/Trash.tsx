import { timestampDate } from '@bufbuild/protobuf/wkt'
import { useMutation, useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { errorText, files, queryClient } from '../api'
import type { TrashItem } from '../gen/syncvault/v1/files_pb'
import { ErrorText, Modal, danger, secondary } from '../ui'

const DAY = 86_400_000

function daysLeft(t: TrashItem) {
  if (!t.purgeAt) return ''
  const n = Math.max(
    0,
    Math.ceil((timestampDate(t.purgeAt).getTime() - Date.now()) / DAY),
  )
  return n === 1 ? '1 day left' : `${n} days left`
}

const refreshAll = () => {
  queryClient.invalidateQueries({ queryKey: ['trash'] })
  queryClient.invalidateQueries({ queryKey: ['folder'] })
}

export default function Trash() {
  const q = useQuery({
    queryKey: ['trash'],
    queryFn: () => files.listTrash({}),
  })
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const [forever, setForever] = useState<TrashItem[] | null>(null)
  const [notice, setNotice] = useState('')
  const items = q.data?.items ?? []
  const chosen = items.filter((t) => t.file && selected.has(t.file.id))

  const restore = useMutation({
    mutationFn: async (list: TrashItem[]) => {
      for (const t of list)
        await files.restoreFromTrash({
          fileId: t.file!.id,
          idempotencyKey: crypto.randomUUID(),
        })
      return list
    },
    onSuccess: (list) => {
      setSelected(new Set())
      setNotice(
        list.length === 1
          ? `Restored “${list[0].file?.name}”.`
          : `Restored ${list.length} items.`,
      )
      refreshAll()
    },
  })

  function toggle(id: string) {
    const next = new Set(selected)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    setSelected(next)
  }

  return (
    <div>
      <h1 className="mb-1 text-2xl font-bold">Trash</h1>
      <p className="mb-4 text-sm text-gray-500">
        Deleted items are kept for 30 days, then removed for good.
      </p>
      <p role="status" className="mb-2 min-h-5 text-sm">
        {notice}
      </p>
      <ErrorText>
        {(q.error && errorText(q.error)) ||
          (restore.error && errorText(restore.error))}
      </ErrorText>
      {chosen.length > 0 && (
        <div
          role="toolbar"
          aria-label="Selection"
          className="mb-3 flex flex-wrap items-center gap-2"
        >
          <span className="mr-auto text-sm">{chosen.length} selected</span>
          <button
            className={secondary}
            disabled={restore.isPending}
            onClick={() => restore.mutate(chosen)}
          >
            Restore selected
          </button>
          <button className={danger} onClick={() => setForever(chosen)}>
            Delete selected forever
          </button>
        </div>
      )}
      {q.isPending ? (
        <p role="status">Loading…</p>
      ) : items.length === 0 ? (
        <p className="rounded-lg border border-dashed border-gray-300 p-8 text-center text-gray-500 dark:border-gray-700">
          Trash is empty.
        </p>
      ) : (
        <ul
          aria-label="Deleted items"
          className="divide-y divide-gray-200 rounded-lg border border-gray-200 dark:divide-gray-800 dark:border-gray-800"
        >
          {items.map((t) => {
            const f = t.file!
            return (
              <li
                key={f.id}
                aria-label={f.name}
                className="flex flex-wrap items-center gap-3 p-3"
              >
                <input
                  type="checkbox"
                  aria-label={`Select ${f.name}`}
                  checked={selected.has(f.id)}
                  onChange={() => toggle(f.id)}
                />
                <span aria-hidden="true">{f.isDir ? '📁' : '📄'}</span>
                <div className="min-w-0 flex-1">
                  <p className="truncate font-medium">{f.name}</p>
                  <p className="text-sm text-gray-500">
                    From {t.originalPath || '/'} · {daysLeft(t)}
                  </p>
                </div>
                <button
                  className={secondary}
                  disabled={restore.isPending}
                  aria-label={`Restore ${f.name}`}
                  onClick={() => restore.mutate([t])}
                >
                  Restore
                </button>
                <button
                  className={danger}
                  aria-label={`Delete ${f.name} forever`}
                  onClick={() => setForever([t])}
                >
                  Delete forever
                </button>
              </li>
            )
          })}
        </ul>
      )}
      {forever && (
        <DeleteForeverDialog
          items={forever}
          onClose={() => setForever(null)}
          onDone={() => setSelected(new Set())}
        />
      )}
    </div>
  )
}

function DeleteForeverDialog({
  items,
  onClose,
  onDone,
}: {
  items: TrashItem[]
  onClose: () => void
  onDone: () => void
}) {
  const m = useMutation({
    mutationFn: async () => {
      for (const t of items)
        await files.delete({
          fileId: t.file!.id,
          permanent: true,
          idempotencyKey: crypto.randomUUID(),
        })
    },
    onSuccess: () => {
      refreshAll()
      onDone()
      onClose()
    },
  })
  const what =
    items.length === 1 ? `“${items[0].file?.name}”` : `${items.length} items`
  return (
    <Modal open onClose={onClose} title={`Delete ${what} forever?`}>
      <p className="mb-2 text-sm">
        This can't be undone. Folders are removed with everything inside them.
      </p>
      <ErrorText>{m.error && errorText(m.error)}</ErrorText>
      <div className="flex justify-end gap-2">
        <button className={secondary} onClick={onClose}>
          Cancel
        </button>
        <button
          className={danger}
          disabled={m.isPending}
          onClick={() => m.mutate()}
        >
          {m.isPending ? 'Deleting…' : 'Delete forever'}
        </button>
      </div>
    </Modal>
  )
}
