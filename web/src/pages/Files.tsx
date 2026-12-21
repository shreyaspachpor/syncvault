import { timestampDate } from '@bufbuild/protobuf/wkt'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
  type MouseEvent,
} from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { errorText, files, queryClient, reasonOf, sharedQuery } from '../api'
import { ErrorReason } from '../gen/syncvault/v1/errors_pb'
import type { FileInfo } from '../gen/syncvault/v1/files_pb'
import {
  danger,
  ErrorText,
  Field,
  link,
  Modal,
  primary,
  secondary,
} from '../ui'
import { ago, fmtBytes } from '../format'
import { downloadFile } from '../upload/download'
import ResumeUploads from '../upload/ResumeUploads'
import UploadPanel from '../upload/UploadPanel'
import { startUploads } from '../upload/uploads'
import { useUnlocked } from '../crypto/useUnlocked'
import { NewVaultDialog, UnlockDialog } from './Encryption'
import LinkDialog from './LinkDialog'
import ShareDialog from './ShareDialog'
import VersionHistory from './VersionHistory'

type SortKey = 'name' | 'size' | 'modified'
type Dialog =
  | { kind: 'new' }
  | { kind: 'vault' }
  | { kind: 'unlock' }
  | { kind: 'rename'; item: FileInfo }
  | { kind: 'move'; items: FileInfo[] }
  | { kind: 'delete'; items: FileInfo[] }
  | { kind: 'history'; item: FileInfo }
  | { kind: 'share'; item: FileInfo }
  | { kind: 'link'; item: FileInfo }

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
const modified = (f: FileInfo) =>
  f.modifiedAt ? timestampDate(f.modifiedAt).getTime() : 0

function sorted(entries: FileInfo[], key: SortKey, asc: boolean) {
  const cmp = (a: FileInfo, b: FileInfo) =>
    key === 'size'
      ? Number(a.size - b.size)
      : key === 'modified'
        ? modified(a) - modified(b)
        : a.name.localeCompare(b.name, undefined, { numeric: true })
  return [...entries].sort(
    (a, b) =>
      Number(b.isDir) - Number(a.isDir) || (asc ? cmp(a, b) : cmp(b, a)),
  )
}

export default function Files() {
  const { folderId = '' } = useParams()
  const navigate = useNavigate()
  const shared = useQuery(sharedQuery)
  const shares = shared.data?.folders ?? []
  // A mount is a folder entry pointing at a shared namespace; opening it lists that namespace's root.
  const mount = shares.find((s) => s.mountId === folderId && folderId)
  const q = useQuery({
    queryKey: ['folder', folderId, mount?.namespaceId ?? ''],
    queryFn: () =>
      files.listFolder(
        mount ? { namespaceId: mount.namespaceId } : { folderId },
      ),
    // Only a folder id can be a mount, so the root need not wait for the share list.
    enabled: !folderId || !shared.isPending,
  })
  const ns = mount?.namespaceId ?? q.data?.path.at(-1)?.namespaceId ?? ''
  const share = ns ? shares.find((s) => s.namespaceId === ns) : undefined
  const readOnly = share?.role === 'viewer'
  // Until a folder has loaded, its namespace (and so whether it is a vault) is unknown: nothing may be added yet.
  const ready = !folderId || !!q.data
  const unlocked = useUnlocked()
  const locked = !!share?.encrypted && !unlocked
  // Where uploads and new folders go: a share's root has no parent id, only its namespace.
  const parentId = mount ? '' : folderId
  const [view, setView] = useState(
    () => (localStorage.getItem('sv.view') as 'list' | 'grid') ?? 'list',
  )
  const [sortKey, setSortKey] = useState<SortKey>('name')
  const [asc, setAsc] = useState(true)
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const [anchor, setAnchor] = useState(0)
  const [focusIdx, setFocusIdx] = useState(0)
  const [dialog, setDialog] = useState<Dialog | null>(null)
  const [dragging, setDragging] = useState(false)
  const [notice, setNotice] = useState('')
  const rows = useRef<(HTMLLIElement | null)[]>([])
  const fileInput = useRef<HTMLInputElement>(null)
  const versionInput = useRef<HTMLInputElement>(null)

  const entries = sorted(q.data?.entries ?? [], sortKey, asc)
  const chosen = entries.filter((e) => selected.has(e.id))

  const download = useMutation({ mutationFn: (id: string) => downloadFile(id) })

  function open(item: FileInfo) {
    if (item.isDir) navigate(`/f/${item.id}`)
    else download.mutate(item.id)
  }

  function upload(list: File[]) {
    if (list.length) startUploads(list, parentId, undefined, ns)
  }

  // Drop files anywhere on the page.
  useEffect(() => {
    let depth = 0
    const hasFiles = (e: DragEvent) => !!e.dataTransfer?.types.includes('Files')
    const enter = (e: DragEvent) => {
      if (!hasFiles(e)) return
      depth++
      setDragging(true)
    }
    const over = (e: DragEvent) => {
      if (hasFiles(e)) e.preventDefault()
    }
    const leave = (e: DragEvent) => {
      if (hasFiles(e) && --depth <= 0) {
        depth = 0
        setDragging(false)
      }
    }
    const drop = (e: DragEvent) => {
      if (!e.dataTransfer || readOnly) return
      e.preventDefault()
      depth = 0
      setDragging(false)
      if (!ready) {
        setNotice('This folder is still loading. Drop the files again.')
        return
      }
      const dropped: File[] = []
      let folders = 0
      for (const item of e.dataTransfer.items) {
        if (item.kind !== 'file') continue
        if (item.webkitGetAsEntry?.()?.isDirectory) folders++
        else {
          const f = item.getAsFile()
          if (f) dropped.push(f)
        }
      }
      setNotice(
        folders
          ? 'Folder upload arrives in a later version. Drop the files inside the folder instead.'
          : '',
      )
      if (dropped.length) startUploads(dropped, parentId, undefined, ns)
    }
    window.addEventListener('dragenter', enter)
    window.addEventListener('dragover', over)
    window.addEventListener('dragleave', leave)
    window.addEventListener('drop', drop)
    return () => {
      window.removeEventListener('dragenter', enter)
      window.removeEventListener('dragover', over)
      window.removeEventListener('dragleave', leave)
      window.removeEventListener('drop', drop)
    }
  }, [parentId, ns, readOnly, ready])

  function focusRow(i: number) {
    const n = Math.max(0, Math.min(entries.length - 1, i))
    setFocusIdx(n)
    rows.current[n]?.focus()
  }

  function toggle(id: string) {
    const next = new Set(selected)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    setSelected(next)
  }

  function clickRow(e: MouseEvent, i: number) {
    setFocusIdx(i)
    const id = entries[i].id
    if (e.shiftKey) {
      const [a, b] = [Math.min(anchor, i), Math.max(anchor, i)]
      setSelected(new Set(entries.slice(a, b + 1).map((x) => x.id)))
      return
    }
    setAnchor(i)
    if (e.ctrlKey || e.metaKey) toggle(id)
    else setSelected(new Set([id]))
  }

  function onKey(e: KeyboardEvent) {
    const item = entries[focusIdx]
    const moves: Record<string, number> = {
      ArrowDown: focusIdx + 1,
      ArrowRight: focusIdx + 1,
      ArrowUp: focusIdx - 1,
      ArrowLeft: focusIdx - 1,
      Home: 0,
      End: entries.length - 1,
    }
    if (e.key in moves) focusRow(moves[e.key])
    else if (e.key === ' ' && item) toggle(item.id)
    else if (e.key === 'Enter' && item) open(item)
    else if (e.key === 'Delete' && !readOnly && (chosen.length || item))
      setDialog({ kind: 'delete', items: chosen.length ? chosen : [item] })
    else return
    e.preventDefault()
  }

  const path = q.data?.path ?? []
  const grid = view === 'grid'

  return (
    <div className={chosen.length ? 'pb-24 sm:pb-0' : ''}>
      <h1 className="mb-1 text-2xl font-bold">Files</h1>
      <nav aria-label="Breadcrumb" className="mb-4 text-sm">
        <ol className="flex flex-wrap items-center gap-1">
          <li>
            <Link to="/" className={link}>
              My files
            </Link>
          </li>
          {share && (
            <li className="flex items-center gap-1">
              <span aria-hidden="true">/</span>
              {mount ? (
                <span aria-current="page" className="font-medium">
                  {share.mountName}
                </span>
              ) : (
                <Link to={`/f/${share.mountId}`} className={link}>
                  {share.mountName}
                </Link>
              )}
            </li>
          )}
          {path.map((p, i) => (
            <li key={p.id} className="flex items-center gap-1">
              <span aria-hidden="true">/</span>
              {i === path.length - 1 ? (
                <span aria-current="page" className="font-medium">
                  {p.name}
                </span>
              ) : (
                <Link to={`/f/${p.id}`} className={link}>
                  {p.name}
                </Link>
              )}
            </li>
          ))}
        </ol>
      </nav>

      {share && share.role !== 'owner' && (
        <p className="mb-2 text-sm text-gray-600 dark:text-gray-400">
          Shared by {share.ownerDisplayName} · you can{' '}
          {readOnly ? 'view and download' : 'edit'}
        </p>
      )}
      <div className="mb-4 flex flex-wrap items-center gap-2">
        {!readOnly && (
          <button
            className={primary}
            disabled={!ready}
            onClick={() => fileInput.current?.click()}
          >
            Upload
          </button>
        )}
        {ready && (
          <input
            ref={fileInput}
            type="file"
            multiple
            aria-label="Upload files"
            className="sr-only"
            tabIndex={-1}
            onChange={(e) => {
              upload([...(e.target.files ?? [])])
              e.target.value = ''
            }}
          />
        )}
        <input
          ref={versionInput}
          type="file"
          aria-label="New version file"
          className="sr-only"
          tabIndex={-1}
          onChange={(e) => {
            const f = e.target.files?.[0]
            const target = chosen[0]
            if (f && chosen.length === 1)
              startUploads(
                [f],
                parentId,
                { fileId: target.id, baseVersion: target.currentVersion },
                ns,
              )
            e.target.value = ''
          }}
        />
        {!readOnly && (
          <button
            className={secondary}
            disabled={!ready}
            onClick={() => setDialog({ kind: 'new' })}
          >
            New folder
          </button>
        )}
        {!ns && !folderId && (
          <button
            className={secondary}
            onClick={() => setDialog({ kind: 'vault' })}
          >
            New vault
          </button>
        )}
        <div className="ml-auto flex items-center gap-2">
          <label className="text-sm" htmlFor="sort">
            Sort by
          </label>
          <select
            id="sort"
            className="rounded-md border border-gray-300 bg-white px-2 py-1.5 text-sm dark:border-gray-700 dark:bg-gray-900"
            value={sortKey}
            onChange={(e) => setSortKey(e.target.value as SortKey)}
          >
            <option value="name">Name</option>
            <option value="size">Size</option>
            <option value="modified">Modified</option>
          </select>
          <button
            className={`${secondary} px-2`}
            aria-label={asc ? 'Sort descending' : 'Sort ascending'}
            onClick={() => setAsc(!asc)}
          >
            {asc ? '↑' : '↓'}
          </button>
          {(['list', 'grid'] as const).map((v) => (
            <button
              key={v}
              className={`${secondary} px-2 ${view === v ? 'bg-gray-200 dark:bg-gray-800' : ''}`}
              aria-pressed={view === v}
              aria-label={v === 'list' ? 'List view' : 'Grid view'}
              onClick={() => {
                setView(v)
                localStorage.setItem('sv.view', v)
              }}
            >
              {v === 'list' ? '☰' : '▦'}
            </button>
          ))}
        </div>
      </div>

      {notice && (
        <p
          role="status"
          className="mb-2 text-sm text-gray-600 dark:text-gray-400"
        >
          {notice}
        </p>
      )}
      {share?.encrypted && (
        <p
          role="status"
          className="mb-2 rounded-md border border-blue-200 bg-blue-50 p-2 text-sm dark:border-blue-900 dark:bg-blue-950"
        >
          🔒 End-to-end encrypted vault: file contents are encrypted on your
          device and the server cannot read them. File names are not hidden.
          {locked && (
            <>
              {' '}
              It is locked.{' '}
              <button
                className={link}
                onClick={() => setDialog({ kind: 'unlock' })}
              >
                Unlock to upload or download
              </button>
            </>
          )}
        </p>
      )}
      <ResumeUploads />
      <UploadPanel />
      <ErrorText>
        {(q.error && errorText(q.error)) ||
          (download.error && errorText(download.error))}
      </ErrorText>

      {q.isPending ? (
        <p role="status">Loading…</p>
      ) : entries.length === 0 ? (
        <p className="rounded-lg border border-dashed border-gray-300 p-8 text-center text-gray-500 dark:border-gray-700">
          {readOnly
            ? 'This folder is empty.'
            : 'This folder is empty. Drop files here or use Upload.'}
        </p>
      ) : (
        <ul
          role="grid"
          aria-label="Files"
          aria-multiselectable="true"
          onKeyDown={onKey}
          className={
            grid
              ? 'grid grid-cols-[repeat(auto-fill,minmax(9rem,1fr))] gap-3'
              : 'divide-y divide-gray-200 rounded-lg border border-gray-200 dark:divide-gray-800 dark:border-gray-800'
          }
        >
          {entries.map((f, i) => {
            const sel = selected.has(f.id)
            const mounted = shares.find((s) => s.mountId === f.id)
            return (
              <li
                key={f.id}
                ref={(el) => {
                  rows.current[i] = el
                }}
                role="row"
                aria-label={f.name}
                aria-selected={sel}
                tabIndex={i === focusIdx ? 0 : -1}
                onClick={(e) => clickRow(e, i)}
                onDoubleClick={() => open(f)}
                className={`flex cursor-default items-center gap-3 p-3 outline-offset-[-2px] focus-visible:outline-2 focus-visible:outline-blue-600 ${grid ? 'flex-col rounded-lg border border-gray-200 text-center dark:border-gray-800' : ''} ${sel ? 'bg-blue-50 dark:bg-blue-950' : ''}`}
              >
                <div role="gridcell" className={grid ? 'self-start' : ''}>
                  <input
                    type="checkbox"
                    aria-label={`Select ${f.name}`}
                    tabIndex={-1}
                    checked={sel}
                    onClick={(e) => e.stopPropagation()}
                    onChange={() => toggle(f.id)}
                  />
                </div>
                <div
                  role="gridcell"
                  className={`min-w-0 ${grid ? '' : 'flex flex-1 items-center gap-3'}`}
                >
                  <span aria-hidden="true" className={grid ? 'text-4xl' : ''}>
                    {f.isDir ? '📁' : '📄'}
                  </span>
                  {f.isDir ? (
                    <Link
                      to={`/f/${f.id}`}
                      tabIndex={-1}
                      className="block truncate font-medium hover:underline"
                      onClick={(e) => e.stopPropagation()}
                    >
                      {f.name}
                    </Link>
                  ) : (
                    <span className="block truncate font-medium">{f.name}</span>
                  )}
                  {mounted && (
                    <span className="shrink-0 rounded bg-blue-100 px-1.5 py-0.5 text-xs font-medium text-blue-800 dark:bg-blue-900 dark:text-blue-100">
                      {mounted.encrypted ? '🔒 Vault' : 'Shared'}
                      {mounted.role !== 'owner' && ` · ${mounted.role}`}
                    </span>
                  )}
                </div>
                <div
                  role="gridcell"
                  className={`text-sm text-gray-500 ${grid ? '' : 'hidden w-48 shrink-0 text-right sm:block'}`}
                >
                  {f.isDir ? '' : fmtBytes(Number(f.size))}
                  {!grid &&
                    f.modifiedAt &&
                    ` · ${ago(timestampDate(f.modifiedAt))}`}
                </div>
              </li>
            )
          })}
        </ul>
      )}

      {chosen.length > 0 && (
        <div
          role="toolbar"
          aria-label="Selection"
          className="fixed inset-x-0 bottom-0 z-10 flex flex-wrap items-center gap-2 border-t border-gray-200 bg-white p-3 sm:static sm:mt-4 sm:rounded-lg sm:border dark:border-gray-800 dark:bg-gray-950"
        >
          <span className="mr-auto text-sm">{chosen.length} selected</span>
          {chosen.length === 1 &&
            chosen[0].isDir &&
            (!ns || shares.some((s) => s.mountId === chosen[0].id)) && (
              <button
                className={secondary}
                onClick={() => setDialog({ kind: 'share', item: chosen[0] })}
              >
                Share
              </button>
            )}
          {chosen.length === 1 &&
            !readOnly &&
            !share?.encrypted &&
            !shares.some((s) => s.mountId === chosen[0].id && s.encrypted) && (
              <button
                className={secondary}
                onClick={() => setDialog({ kind: 'link', item: chosen[0] })}
              >
                Get link
              </button>
            )}
          {chosen.length === 1 && !readOnly && (
            <button
              className={secondary}
              onClick={() => setDialog({ kind: 'rename', item: chosen[0] })}
            >
              Rename
            </button>
          )}
          {!readOnly && (
            <button
              className={secondary}
              onClick={() => setDialog({ kind: 'move', items: chosen })}
            >
              Move
            </button>
          )}
          {chosen.length === 1 && !chosen[0].isDir && (
            <button
              className={secondary}
              disabled={download.isPending}
              onClick={() => download.mutate(chosen[0].id)}
            >
              {download.isPending ? 'Downloading…' : 'Download'}
            </button>
          )}
          {chosen.length === 1 && !chosen[0].isDir && (
            <>
              <button
                className={secondary}
                onClick={() => setDialog({ kind: 'history', item: chosen[0] })}
              >
                Version history
              </button>
              {!readOnly && (
                <button
                  className={secondary}
                  onClick={() => versionInput.current?.click()}
                >
                  Upload new version
                </button>
              )}
            </>
          )}
          {!readOnly && (
            <button
              className={danger}
              onClick={() => setDialog({ kind: 'delete', items: chosen })}
            >
              Delete
            </button>
          )}
          <button className={link} onClick={() => setSelected(new Set())}>
            Clear selection
          </button>
        </div>
      )}

      {dragging && (
        <div
          aria-hidden="true"
          className="pointer-events-none fixed inset-0 z-20 flex items-center justify-center bg-blue-600/20 text-xl font-semibold text-blue-900 dark:text-blue-100"
        >
          Drop files to upload
        </div>
      )}

      {dialog?.kind === 'vault' && (
        <NewVaultDialog onClose={() => setDialog(null)} />
      )}
      {dialog?.kind === 'unlock' && (
        <UnlockDialog onClose={() => setDialog(null)} />
      )}
      {(dialog?.kind === 'new' || dialog?.kind === 'rename') && (
        <NameDialog
          dialog={dialog}
          parentId={parentId}
          namespaceId={ns}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.kind === 'move' && (
        <MoveDialog
          items={dialog.items}
          namespaceId={ns}
          rootName={share?.mountName ?? 'My files'}
          onClose={() => setDialog(null)}
          onDone={() => setSelected(new Set())}
        />
      )}
      {dialog?.kind === 'history' && (
        <VersionHistory
          file={dialog.item}
          readOnly={readOnly}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.kind === 'share' && (
        <ShareDialog
          folder={dialog.item}
          share={shares.find((s) => s.mountId === dialog.item.id)}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.kind === 'link' && (
        <LinkDialog file={dialog.item} onClose={() => setDialog(null)} />
      )}
      {dialog?.kind === 'delete' && (
        <DeleteDialog
          items={dialog.items}
          onClose={() => setDialog(null)}
          onDone={() => setSelected(new Set())}
        />
      )}
    </div>
  )
}

function NameDialog({
  dialog,
  parentId,
  namespaceId,
  onClose,
}: {
  dialog: { kind: 'new' } | { kind: 'rename'; item: FileInfo }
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
      <form onSubmit={submit} className="flex flex-col gap-3">
        <Field
          label="Name"
          required
          autoFocus
          value={name}
          onChange={(e) => setName(e.target.value)}
        />
        <ErrorText>{m.error && nameError(m.error)}</ErrorText>
        <div className="flex justify-end gap-2">
          <button type="button" className={secondary} onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className={primary} disabled={m.isPending}>
            {dialog.kind === 'rename' ? 'Save' : 'Create'}
          </button>
        </div>
      </form>
    </Modal>
  )
}

/** Moves stay inside the current namespace (own files or one share). */
function MoveDialog({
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
  return (
    <Modal
      open
      onClose={onClose}
      title={`Move ${items.length === 1 ? items[0].name : `${items.length} items`}`}
    >
      <nav
        aria-label="Destination folder"
        className="mb-2 flex flex-wrap gap-1 text-sm"
      >
        <button className={link} onClick={() => setDest('')}>
          {rootName}
        </button>
        {path.map((p) => (
          <span key={p.id} className="flex gap-1">
            <span aria-hidden="true">/</span>
            <button className={link} onClick={() => setDest(p.id)}>
              {p.name}
            </button>
          </span>
        ))}
      </nav>
      <ul className="mb-3 max-h-60 overflow-auto rounded-md border border-gray-200 dark:border-gray-800">
        {q.data?.entries
          .filter((e) => e.isDir && !moving.has(e.id))
          .map((e) => (
            <li key={e.id}>
              <button
                className="w-full px-3 py-2 text-left text-sm hover:bg-gray-100 focus-visible:outline-2 focus-visible:outline-blue-600 dark:hover:bg-gray-800"
                onClick={() => setDest(e.id)}
              >
                📁 {e.name}
              </button>
            </li>
          ))}
      </ul>
      <ErrorText>{m.error && nameError(m.error)}</ErrorText>
      <div className="flex justify-end gap-2">
        <button className={secondary} onClick={onClose}>
          Cancel
        </button>
        <button
          className={primary}
          disabled={m.isPending}
          onClick={() => m.mutate()}
        >
          Move here
        </button>
      </div>
    </Modal>
  )
}

function DeleteDialog({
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
    <Modal
      open
      onClose={onClose}
      title={`Delete ${items.length === 1 ? items[0].name : `${items.length} items`}?`}
    >
      <p className="mb-2 text-sm">
        Folders are deleted with everything inside them.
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
          {m.isPending ? 'Deleting…' : 'Delete'}
        </button>
      </div>
    </Modal>
  )
}
