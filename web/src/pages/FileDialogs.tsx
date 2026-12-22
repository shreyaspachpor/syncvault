import { useMutation, useQuery } from '@tanstack/react-query'
import { ChevronRight } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { errorText, files, queryClient, reasonOf } from '../api'
import { Button } from '../components/button'
import { DialogFooter } from '../components/dialog-footer'
import { FileTile } from '../components/file-icon'
import { Skeleton } from '../components/skeleton'
import { ErrorReason } from '../gen/syncvault/v1/errors_pb'
import type { FileInfo } from '../gen/syncvault/v1/files_pb'
import { ErrorText, Field, Modal } from '../ui'
import type { Dialog } from './fileActions'

function nameError(e: unknown) {
  switch (reasonOf(e)) {
    case ErrorReason.NAME_INVALID:
      return "That name isn't allowed. Names can't contain /, can't be . or .. and must be under 255 bytes."
    case ErrorReason.NAME_TAKEN:
      return 'Something with this name is already here (names ignore upper and lower case).'
  }
  return errorText(e)
}

const invalidate = () => queryClient.invalidateQueries({ queryKey: ['folder'] })

const itemsTitle = (items: FileInfo[]) =>
  items.length === 1 ? items[0].name : `${items.length} items`

export function NameDialog({
  dialog,
  parentId,
  namespaceId,
  onClose,
}: {
  dialog: Extract<Dialog, { kind: 'new' | 'rename' }>
  parentId: string
  namespaceId: string
  onClose: () => void
}) {
  const [name, setName] = useState(
    dialog.kind === 'rename' ? dialog.item.name : '',
  )
  const m = useMutation({
    mutationFn: async (n: string) => {
      const idempotencyKey = crypto.randomUUID()
      if (dialog.kind === 'rename')
        await files.move({
          fileId: dialog.item.id,
          newParentId: dialog.item.parentId,
          newName: n,
          idempotencyKey,
        })
      else
        await files.createFolder({
          namespaceId,
          parentId,
          name: n,
          idempotencyKey,
        })
    },
    onSuccess: () => {
      invalidate()
      onClose()
    },
  })
  function submit(e: FormEvent) {
    e.preventDefault()
    m.mutate(name.trim())
  }
  return (
    <Modal
      open
      onClose={onClose}
      title={
        dialog.kind === 'rename' ? `Rename ${dialog.item.name}` : 'New folder'
      }
    >
      <form onSubmit={submit}>
        <Field
          label="Name"
          required
          autoFocus
          value={name}
          onChange={(e) => setName(e.target.value)}
        />
        <ErrorText>{m.error && nameError(m.error)}</ErrorText>
        <DialogFooter>
          <Button type="button" variant="outline" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" pending={m.isPending}>
            {dialog.kind === 'rename' ? 'Save' : 'Create'}
          </Button>
        </DialogFooter>
      </form>
    </Modal>
  )
}

/** Moves stay inside the current namespace (own files or one share). */
export function MoveDialog({
  items,
  namespaceId,
  rootName,
  onClose,
  onDone,
}: {
  items: FileInfo[]
  namespaceId: string
  rootName: string
  onClose: () => void
  onDone: () => void
}) {
  const [dest, setDest] = useState('')
  const q = useQuery({
    queryKey: ['folder', dest, namespaceId],
    queryFn: () => files.listFolder({ namespaceId, folderId: dest }),
  })
  const m = useMutation({
    mutationFn: async () => {
      for (const it of items)
        await files.move({
          fileId: it.id,
          newParentId: dest,
          newName: it.name,
          idempotencyKey: crypto.randomUUID(),
        })
    },
    onSuccess: () => {
      invalidate()
      onDone()
      onClose()
    },
  })
  const moving = new Set(items.map((i) => i.id))
  const path = q.data?.path ?? []
  const folders =
    q.data?.entries.filter((e) => e.isDir && !moving.has(e.id)) ?? []
  // The crumb for the folder the items would land in.
  const here = (id: string) =>
    id === dest ? 'bg-marigold-soft text-gray-900! dark:text-gray-100!' : ''
  const crumb =
    'rounded-md px-1.5 py-0.5 text-sm font-medium text-gray-600 hover:text-gray-900 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring dark:text-gray-300 dark:hover:text-gray-100'
  return (
    <Modal open onClose={onClose} title={`Move ${itemsTitle(items)}`}>
      <nav
        aria-label="Destination folder"
        className="mb-2 flex flex-wrap items-center gap-1"
      >
        <button className={`${crumb} ${here('')}`} onClick={() => setDest('')}>
          {rootName}
        </button>
        {path.map((p) => (
          <span key={p.id} className="flex items-center gap-1">
            <ChevronRight
              aria-hidden="true"
              className="size-3.5 text-gray-500"
            />
            <button
              className={`${crumb} ${here(p.id)}`}
              onClick={() => setDest(p.id)}
            >
              {p.name}
            </button>
          </span>
        ))}
      </nav>
      <ul className="h-56 divide-y divide-gray-200 overflow-auto border-y border-gray-200 dark:divide-gray-800 dark:border-gray-800">
        {q.isPending &&
          [0, 1, 2].map((i) => (
            <li key={i} className="px-3 py-3">
              <Skeleton className="h-4 w-1/2" />
            </li>
          ))}
        {folders.map((e) => (
          <li key={e.id}>
            <button
              className="flex min-h-11 w-full items-center gap-3 px-3 text-left text-sm outline-none hover:bg-accent focus-visible:bg-accent focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset"
              onClick={() => setDest(e.id)}
            >
              <FileTile name={e.name} isDir className="size-8 shrink-0" />
              <span className="truncate">{e.name}</span>
            </button>
          </li>
        ))}
        {q.data && folders.length === 0 && (
          <li className="px-3 py-3 text-sm text-gray-500">
            No folders in here.
          </li>
        )}
      </ul>
      <ErrorText>{m.error && nameError(m.error)}</ErrorText>
      <DialogFooter>
        <Button variant="outline" onClick={onClose}>
          Cancel
        </Button>
        <Button pending={m.isPending} onClick={() => m.mutate()}>
          Move here
        </Button>
      </DialogFooter>
    </Modal>
  )
}

export function DeleteDialog({
  items,
  onClose,
  onDone,
}: {
  items: FileInfo[]
  onClose: () => void
  onDone: () => void
}) {
  const m = useMutation({
    mutationFn: async () => {
      for (const it of items)
        await files.delete({
          fileId: it.id,
          idempotencyKey: crypto.randomUUID(),
        })
    },
    onSuccess: () => {
      invalidate()
      onDone()
      onClose()
    },
  })
  return (
    <Modal open onClose={onClose} title={`Delete ${itemsTitle(items)}?`}>
      <p className="text-sm text-gray-600 dark:text-gray-300">
        Folders are deleted with everything inside them.
      </p>
      <ErrorText>{m.error && errorText(m.error)}</ErrorText>
      <DialogFooter>
        <Button variant="outline" onClick={onClose}>
          Cancel
        </Button>
        <Button
          variant="destructive"
          pending={m.isPending}
          onClick={() => m.mutate()}
        >
          {m.isPending ? 'Deleting…' : 'Delete'}
        </Button>
      </DialogFooter>
    </Modal>
  )
}
