import { timestampDate } from '@bufbuild/protobuf/wkt'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  ArrowDown,
  ArrowUp,
  ChevronRight,
  FolderLock,
  FolderPlus,
  LayoutGrid,
  List,
  Lock,
  Upload,
} from 'lucide-react'
import {
  useEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type MouseEvent,
} from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { errorText, files, sharedQuery, useDemo } from '../api'
import { Button } from '../components/button'
import { FileTile } from '../components/file-icon'
import { Segment, SegmentedGroup } from '../components/segmented'
import { Skeleton } from '../components/skeleton'
import type { FileInfo } from '../gen/syncvault/v1/files_pb'
import { downloadFile } from '../upload/download'
import ResumeUploads from '../upload/ResumeUploads'
import UploadPanel from '../upload/UploadPanel'
import { startUploads } from '../upload/uploads'
import { useUnlocked } from '../crypto/useUnlocked'
import { ErrorText, Select, link } from '../ui'
import { NewVaultDialog, UnlockDialog } from './Encryption'
import { DeleteDialog, MoveDialog, NameDialog } from './FileDialogs'
import FileRow, { listCols } from './FileRow'
import { fileActions, type ActionContext, type Dialog } from './fileActions'
import LinkDialog from './LinkDialog'
import SelectionBar from './SelectionBar'
import ShareDialog from './ShareDialog'
import VersionHistory from './VersionHistory'

type SortKey = 'name' | 'size' | 'modified'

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

// Measuring every row on each reorder gets slow in big folders.
const MAX_GLIDING_ROWS = 100

const tiles = 'grid grid-cols-[repeat(auto-fill,minmax(10rem,1fr))] gap-3'

/** Placeholder with the same row heights and columns as the list, so nothing jumps when the folder arrives. */
function LoadingFiles({ grid }: { grid: boolean }) {
  const n = [0, 1, 2, 3, 4, 5, 6, 7]
  return (
    <div role="status">
      <span className="sr-only">Loading…</span>
      {grid ? (
        <div className={tiles}>
          {n.map((i) => (
            <div
              key={i}
              className="rounded-xl border border-gray-200 p-2 dark:border-gray-800"
            >
              <Skeleton className="aspect-[4/3] rounded-lg" />
              <Skeleton className="mx-1 mt-3 mb-2 h-4 w-2/3" />
            </div>
          ))}
        </div>
      ) : (
        <div className="divide-y divide-gray-200 border-b border-gray-200 dark:divide-gray-800 dark:border-gray-800">
          <div className="hidden h-12 md:block" />
          {n.map((i) => (
            <div
              key={i}
              className={`grid min-h-14 items-center gap-3 px-3 ${listCols}`}
            >
              <Skeleton className="size-4" />
              <div className="flex items-center gap-3">
                <Skeleton className="size-10 shrink-0" />
                <Skeleton className="h-4 w-1/2 max-w-64" />
              </div>
              <Skeleton className="hidden h-4 w-20 md:block" />
              <Skeleton className="hidden h-4 w-12 justify-self-end md:block" />
              <span />
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

function EmptyFolder({
  readOnly,
  onPick,
}: {
  readOnly: boolean
  onPick: () => void
}) {
  return (
    <div className="flex flex-col items-center gap-3 border-y border-gray-200 px-4 py-14 text-center dark:border-gray-800">
      <FileTile name="" isDir className="size-16" />
      <p className="max-w-sm text-sm text-gray-600 dark:text-gray-300">
        {readOnly
          ? 'This folder is empty.'
          : 'This folder is empty. Drop files here or use Upload.'}
      </p>
      {!readOnly && (
        <Button variant="outline" onClick={onPick}>
          <Upload aria-hidden="true" />
          Choose files
        </Button>
      )}
    </div>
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
  const demo = useDemo()
  const readOnly = demo || share?.role === 'viewer'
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
  // What the folder held on first paint; only rows that arrive later fade in.
  const [first, setFirst] = useState<{ folder: string; ids: Set<string> }>()
  if (q.data && first?.folder !== folderId)
    setFirst({
      folder: folderId,
      ids: new Set(q.data.entries.map((e) => e.id)),
    })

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
      if (!e.dataTransfer) return
      // Also when nothing may be added, or the browser opens the dropped file instead of this page.
      if (hasFiles(e)) e.preventDefault()
      if (readOnly) return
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

  const ctx: ActionContext = {
    ns,
    shares,
    share,
    readOnly,
    demo,
    open: setDialog,
    download: (id) => download.mutate(id),
    downloading: download.isPending,
    pickVersion: () => document.getElementById('new-version')?.click(),
  }
  const grid = view === 'grid'
  const path = q.data?.path ?? []
  // Ancestors are links; the last one is the page title.
  const crumbs = [
    { key: 'root', name: 'My files', to: '/' },
    ...(share
      ? [{ key: 'share', name: share.mountName, to: `/f/${share.mountId}` }]
      : []),
    ...path.map((p) => ({ key: p.id, name: p.name, to: `/f/${p.id}` })),
  ]
  const loadingFolder = !!folderId && q.isPending

  function sortBy(key: SortKey) {
    if (key === sortKey) setAsc(!asc)
    else {
      setSortKey(key)
      setAsc(true)
    }
  }
  const head = (key: SortKey, label: string, end?: boolean) => (
    <button
      className={`inline-flex items-center gap-1 rounded text-[13px] font-medium outline-none hover:text-gray-900 focus-visible:ring-2 focus-visible:ring-ring dark:hover:text-gray-100 ${end ? 'justify-self-end' : 'justify-self-start'} ${key === sortKey ? 'text-gray-900 dark:text-gray-100' : ''}`}
      onClick={() => sortBy(key)}
    >
      {label}
      {key === sortKey &&
        (asc ? (
          <ArrowUp aria-hidden="true" className="size-3" />
        ) : (
          <ArrowDown aria-hidden="true" className="size-3" />
        ))}
    </button>
  )

  return (
    <div className={chosen.length ? 'pb-44 md:pb-20' : ''}>
      <header className="mb-5">
        <nav aria-label="Breadcrumb">
          <ol className="flex flex-wrap items-center gap-x-1.5 font-display text-2xl leading-9 font-bold tracking-tight md:text-[28px]">
            {loadingFolder ? (
              <>
                <li>
                  <Link
                    to="/"
                    className="text-gray-500 hover:text-gray-900 dark:hover:text-gray-100"
                  >
                    My files
                  </Link>
                </li>
                <li aria-hidden="true">
                  <Skeleton className="h-7 w-32" />
                </li>
              </>
            ) : (
              crumbs.map((c, i) => (
                <li key={c.key} className="flex min-w-0 items-center gap-1.5">
                  {i > 0 && (
                    <ChevronRight
                      aria-hidden="true"
                      className="size-5 shrink-0 text-gray-400"
                    />
                  )}
                  {i === crumbs.length - 1 ? (
                    <h1 aria-current="page" className="truncate">
                      {c.name}
                    </h1>
                  ) : (
                    <Link
                      to={c.to}
                      className="truncate rounded text-gray-500 outline-none hover:text-gray-900 focus-visible:ring-2 focus-visible:ring-ring dark:hover:text-gray-100"
                    >
                      {c.name}
                    </Link>
                  )}
                </li>
              ))
            )}
          </ol>
        </nav>
        {share && share.role !== 'owner' && (
          <p className="mt-1 text-sm text-gray-500">
            Shared by {share.ownerDisplayName} · you can{' '}
            {readOnly ? 'view and download' : 'edit'}
          </p>
        )}
      </header>

      <div className="mb-4 flex flex-wrap items-center gap-2">
        {!readOnly && (
          <Button
            className="max-md:px-3"
            disabled={!ready}
            onClick={() => fileInput.current?.click()}
          >
            <Upload aria-hidden="true" />
            Upload
          </Button>
        )}
        {ready && !readOnly && (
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
          id="new-version"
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
          <Button
            variant="outline"
            className="max-md:px-3"
            disabled={!ready}
            onClick={() => setDialog({ kind: 'new' })}
          >
            <FolderPlus aria-hidden="true" />
            New folder
          </Button>
        )}
        {!demo && !ns && !folderId && (
          <Button
            variant="outline"
            className="max-md:px-3"
            onClick={() => setDialog({ kind: 'vault' })}
          >
            <FolderLock aria-hidden="true" />
            New vault
          </Button>
        )}
        <div className="ml-auto flex items-center gap-2">
          <Select
            aria-label="Sort by"
            className="h-9! pointer-coarse:h-11!"
            value={sortKey}
            onChange={(e) => setSortKey(e.target.value as SortKey)}
          >
            <option value="name">Name</option>
            <option value="size">Size</option>
            <option value="modified">Modified</option>
          </Select>
          <Button
            variant="outline"
            size="icon"
            aria-label={asc ? 'Sort descending' : 'Sort ascending'}
            title={asc ? 'Sort descending' : 'Sort ascending'}
            onClick={() => setAsc(!asc)}
          >
            {asc ? (
              <ArrowUp aria-hidden="true" />
            ) : (
              <ArrowDown aria-hidden="true" />
            )}
          </Button>
          <SegmentedGroup label="View">
            {(['list', 'grid'] as const).map((v) => (
              <Segment
                key={v}
                active={view === v}
                aria-label={v === 'list' ? 'List view' : 'Grid view'}
                title={v === 'list' ? 'List view' : 'Grid view'}
                onClick={() => {
                  setView(v)
                  localStorage.setItem('sv.view', v)
                }}
              >
                {v === 'list' ? (
                  <List aria-hidden="true" />
                ) : (
                  <LayoutGrid aria-hidden="true" />
                )}
              </Segment>
            ))}
          </SegmentedGroup>
        </div>
      </div>

      {notice && (
        <p
          role="status"
          className="mb-3 text-sm text-gray-600 dark:text-gray-300"
        >
          {notice}
        </p>
      )}
      {share?.encrypted && (
        <div className="mb-4 flex gap-2.5 rounded-xl bg-mist p-3 text-sm text-blue-900 dark:text-blue-100">
          <Lock aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          <p role="status">
            End-to-end encrypted vault: file contents are encrypted on your
            device and the server cannot read them. File names are not hidden.
            {locked && (
              <>
                {' '}
                It is locked.{' '}
                <button
                  className={`${link} text-inherit! underline`}
                  onClick={() => setDialog({ kind: 'unlock' })}
                >
                  Unlock to upload or download
                </button>
              </>
            )}
          </p>
        </div>
      )}
      {!demo && <ResumeUploads />}
      <UploadPanel />
      <ErrorText>
        {(q.error && errorText(q.error)) ||
          (download.error && errorText(download.error))}
      </ErrorText>

      {q.isPending ? (
        <LoadingFiles grid={grid} />
      ) : entries.length === 0 ? (
        <EmptyFolder
          readOnly={readOnly}
          onPick={() => fileInput.current?.click()}
        />
      ) : (
        <div>
          {!grid && (
            <div
              className={`hidden h-12 items-center gap-3 border-b border-gray-200 px-3 text-gray-500 md:grid dark:border-gray-800 ${listCols}`}
            >
              <span />
              {head('name', 'Name')}
              {head('modified', 'Modified')}
              {head('size', 'Size', true)}
              <span />
            </div>
          )}
          <ul
            role="grid"
            aria-label="Files"
            aria-multiselectable="true"
            onKeyDown={onKey}
            className={
              grid
                ? tiles
                : 'divide-y divide-gray-200 border-b border-gray-200 dark:divide-gray-800 dark:border-gray-800'
            }
          >
            {entries.map((f, i) => (
              <FileRow
                key={f.id}
                f={f}
                grid={grid}
                index={i}
                glide={entries.length <= MAX_GLIDING_ROWS}
                arrived={
                  entries.length <= MAX_GLIDING_ROWS && !first?.ids.has(f.id)
                }
                selected={selected.has(f.id)}
                tabIndex={i === focusIdx ? 0 : -1}
                mounted={shares.find((s) => s.mountId === f.id)}
                actions={fileActions([f], ctx)}
                rowRef={(el) => {
                  rows.current[i] = el
                }}
                onRowClick={(e) => clickRow(e, i)}
                onOpen={() => open(f)}
                onToggle={() => toggle(f.id)}
                onSelectOnly={() => {
                  setFocusIdx(i)
                  setSelected(new Set([f.id]))
                }}
              />
            ))}
          </ul>
        </div>
      )}

      {chosen.length > 0 && (
        <SelectionBar
          count={chosen.length}
          actions={fileActions(chosen, ctx)}
          onClear={() => setSelected(new Set())}
        />
      )}

      {dragging && !readOnly && (
        <div
          aria-hidden="true"
          className="pointer-events-none fixed inset-0 z-30 bg-white/90 p-3 dark:bg-gray-950/90"
        >
          <div className="flex size-full flex-col items-center justify-center gap-3 rounded-2xl border-2 border-dashed border-primary bg-marigold-soft text-gray-900 dark:border-blue-300 dark:text-gray-100">
            <Upload className="size-10" strokeWidth={1.5} />
            <p className="text-xl font-semibold">Drop files to upload</p>
          </div>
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
