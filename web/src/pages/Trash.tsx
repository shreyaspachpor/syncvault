import { timestampDate } from '@bufbuild/protobuf/wkt'
import { useMutation, useQuery } from '@tanstack/react-query'
import { Trash2, Undo2 } from 'lucide-react'
import { useState } from 'react'
import { errorText, files, queryClient, useDemo } from '../api'
import type { TrashItem } from '../gen/syncvault/v1/files_pb'
import { Button } from '../components/button'
import { EmptyState, PageHeader, SuccessTick } from '../components/feedback'
import { FileTile } from '../components/file-icon'
import { List, ListSkeleton } from '../components/list'
import { ErrorText, Modal } from '../ui'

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
  const demo = useDemo()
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
      <PageHeader
        title="Trash"
        description="Deleted items are kept for 30 days, then removed for good."
      />
      <p
        role="status"
        className={
          notice
            ? 'mb-3 flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300'
            : 'sr-only'
        }
      >
        {notice && <SuccessTick className="text-blue-600 dark:text-blue-400" />}
        {notice}
      </p>
      <div className="-my-2">
        <ErrorText>
          {(q.error && errorText(q.error)) ||
            (restore.error && errorText(restore.error))}
        </ErrorText>
      </div>
      {chosen.length > 0 && (
        <div
          role="toolbar"
          aria-label="Selection"
          className="mb-3 flex flex-wrap items-center gap-2 rounded-xl border border-gray-200 bg-gray-50 px-4 py-2 dark:border-gray-800 dark:bg-gray-900"
        >
          <span className="mr-auto text-sm font-medium">
            {chosen.length} selected
          </span>
          <Button
            variant="outline"
            size="sm"
            disabled={restore.isPending}
            onClick={() => restore.mutate(chosen)}
          >
            Restore selected
          </Button>
          <Button
            variant="destructive"
            size="sm"
            onClick={() => setForever(chosen)}
          >
            Delete selected forever
          </Button>
        </div>
      )}
      {q.isPending ? (
        <ListSkeleton />
      ) : items.length === 0 ? (
        <EmptyState icon={Trash2}>
          Trash is empty.
          <span className="mt-1 block">
            Deleted files and folders wait here before they are removed.
          </span>
        </EmptyState>
      ) : (
        <List aria-label="Deleted items">
          {items.map((t) => {
            const f = t.file!
            return (
              <li
                key={f.id}
                aria-label={f.name}
                className={`flex flex-wrap items-center gap-x-3 gap-y-1 px-4 py-3 ${selected.has(f.id) ? 'bg-marigold-soft' : 'hover:bg-accent/60'}`}
              >
                {!demo && (
                  <input
                    type="checkbox"
                    aria-label={`Select ${f.name}`}
                    checked={selected.has(f.id)}
                    onChange={() => toggle(f.id)}
                  />
                )}
                <FileTile name={f.name} isDir={f.isDir} />
                <div className="min-w-0 flex-1 basis-40">
                  <p className="truncate font-medium">{f.name}</p>
                  <p className="truncate text-[13px] text-gray-500 tabular-nums">
                    From {t.originalPath || '/'} · {daysLeft(t)}
                  </p>
                </div>
                {!demo && (
                  <div className="ml-auto flex gap-1">
                    <Button
                      variant="ghost"
                      size="sm"
                      disabled={restore.isPending}
                      aria-label={`Restore ${f.name}`}
                      onClick={() => restore.mutate([t])}
                    >
                      <Undo2 /> Restore
                    </Button>
                    <Button
                      variant="ghost"
                      size="sm"
                      className="text-red-700 hover:bg-red-600/10 hover:text-red-700 dark:text-red-400 dark:hover:text-red-400"
                      aria-label={`Delete ${f.name} forever`}
                      onClick={() => setForever([t])}
                    >
                      Delete forever
                    </Button>
                  </div>
                )}
              </li>
            )
          })}
        </List>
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
      <div className="-my-2">
        <ErrorText>{m.error && errorText(m.error)}</ErrorText>
      </div>
      <div className="flex justify-end gap-2">
        <Button variant="outline" onClick={onClose}>
          Cancel
        </Button>
        <Button
          variant="destructive"
          disabled={m.isPending}
          onClick={() => m.mutate()}
        >
          {m.isPending ? 'Deleting…' : 'Delete forever'}
        </Button>
      </div>
    </Modal>
  )
}
