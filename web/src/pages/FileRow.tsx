import { timestampDate } from '@bufbuild/protobuf/wkt'
import { Lock, MoreHorizontal } from 'lucide-react'
import { motion } from 'motion/react'
import { useEffect, useRef, useState, type MouseEvent, type Ref } from 'react'
import { Link } from 'react-router'
import { Badge } from '../components/feedback'
import { Button } from '../components/button'
import { FileTile } from '../components/file-icon'
import type { FileInfo } from '../gen/syncvault/v1/files_pb'
import type { SharedFolder } from '../gen/syncvault/v1/share_pb'
import { ago, fmtBytes } from '../format'
import type { FileAction } from './fileActions'

/** Columns of the list: tick, name, modified, size, menu. The header in Files.tsx uses the same. */
export const listCols =
  'grid-cols-[1.25rem_minmax(0,1fr)_2.25rem] md:grid-cols-[1.25rem_minmax(0,1fr)_8rem_6rem_2.25rem]'

const stop = (e: { stopPropagation: () => void }) => e.stopPropagation()

export default function FileRow({
  f,
  grid,
  index,
  glide,
  arrived,
  selected,
  tabIndex,
  mounted,
  actions,
  rowRef,
  onRowClick,
  onOpen,
  onToggle,
  onSelectOnly,
}: {
  f: FileInfo
  grid: boolean
  index: number
  glide: boolean
  arrived: boolean
  selected: boolean
  tabIndex: number
  mounted?: SharedFolder
  actions: FileAction[]
  rowRef: Ref<HTMLLIElement>
  onRowClick: (e: MouseEvent) => void
  onOpen: () => void
  onToggle: () => void
  onSelectOnly: () => void
}) {
  const [menu, setMenu] = useState(false)
  const [up, setUp] = useState(false)
  const menuBox = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!menu) return
    const away = (e: PointerEvent) => {
      if (!menuBox.current?.contains(e.target as Node)) setMenu(false)
    }
    document.addEventListener('pointerdown', away)
    return () => document.removeEventListener('pointerdown', away)
  }, [menu])

  const when = f.modifiedAt ? timestampDate(f.modifiedAt) : undefined
  const size = f.isDir ? '' : fmtBytes(Number(f.size))
  const name = f.isDir ? (
    <Link
      to={`/f/${f.id}`}
      tabIndex={-1}
      className="block truncate font-medium hover:underline"
      onClick={stop}
    >
      {f.name}
    </Link>
  ) : (
    <span className="block truncate font-medium">{f.name}</span>
  )
  const badge = mounted && (
    <Badge className="shrink-0">
      {mounted.encrypted && (
        <>
          <Lock aria-hidden="true" className="size-3" />
          <span className="sr-only">🔒 </span>
        </>
      )}
      {mounted.encrypted ? 'Vault' : 'Shared'}
      {mounted.role !== 'owner' && ` · ${mounted.role}`}
    </Badge>
  )
  const tick = (
    <label className="-m-3 grid place-items-center p-3" onClick={stop}>
      <input
        type="checkbox"
        aria-label={`Select ${f.name}`}
        tabIndex={-1}
        checked={selected}
        onClick={stop}
        onChange={onToggle}
      />
    </label>
  )
  // A folder in a look-only view has nothing to offer.
  const more = actions.length > 0 && (
    <div ref={menuBox} className="relative" onClick={stop}>
      <Button
        variant="ghost"
        size="icon-sm"
        tabIndex={-1}
        aria-label={`More actions for ${f.name}`}
        title="More actions"
        aria-haspopup="menu"
        aria-expanded={menu}
        className="text-gray-500 hover:text-gray-900 dark:hover:text-gray-100"
        onKeyDown={stop}
        onClick={(e) => {
          // Open upwards when there is no room below (the phone tab bar takes the bottom edge).
          setUp(
            window.innerHeight -
              e.currentTarget.getBoundingClientRect().bottom <
              360,
          )
          setMenu(!menu)
        }}
      >
        <MoreHorizontal aria-hidden="true" />
      </Button>
      {menu && (
        <motion.div
          role="menu"
          aria-label={`Actions for ${f.name}`}
          initial={{ opacity: 0, scale: 0.95 }}
          animate={{ opacity: 1, scale: 1 }}
          transition={{ duration: 0.14 }}
          style={{ originX: 1, originY: up ? 1 : 0 }}
          className={`absolute right-0 z-20 min-w-48 ${up ? 'bottom-full mb-1' : 'top-full mt-1'} rounded-xl border border-gray-200 bg-white p-1 shadow-lg dark:border-gray-800 dark:bg-gray-900`}
          onKeyDown={(e) => {
            e.stopPropagation()
            if (e.key === 'Escape') setMenu(false)
          }}
        >
          {actions.map(({ key, label, icon: Icon, run, busy, danger }) => (
            <button
              key={key}
              role="menuitem"
              disabled={busy}
              className={`flex min-h-9 w-full items-center gap-2.5 rounded-md px-2.5 text-left text-sm outline-none hover:bg-accent focus-visible:bg-accent pointer-coarse:min-h-11 ${danger ? 'text-red-600 dark:text-red-400' : ''}`}
              onClick={() => {
                setMenu(false)
                onSelectOnly()
                run()
              }}
            >
              <Icon aria-hidden="true" className="size-4" />
              {label}
            </button>
          ))}
        </motion.div>
      )}
    </div>
  )

  return (
    <motion.li
      // No exit animation: a removed row must leave the DOM at once.
      layout={glide ? 'position' : false}
      layoutDependency={index}
      initial={arrived ? { opacity: 0 } : false}
      animate={{ opacity: 1 }}
      transition={{ duration: 0.22 }}
      ref={rowRef}
      role="row"
      aria-label={f.name}
      aria-selected={selected}
      tabIndex={tabIndex}
      onClick={onRowClick}
      onDoubleClick={onOpen}
      // A gliding row is its own stacking context, so the one with the open menu goes on top.
      className={`relative ${menu ? 'z-20' : ''} cursor-default outline-none select-none focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring ${
        grid
          ? `flex flex-col rounded-xl border p-2 transition-colors ${selected ? 'border-marigold bg-marigold-soft' : 'border-gray-200 hover:bg-gray-50 dark:border-gray-800 dark:hover:bg-gray-900'}`
          : `grid min-h-14 items-center gap-3 px-3 transition-colors ${listCols} ${selected ? 'bg-marigold-soft' : 'hover:bg-gray-50 dark:hover:bg-gray-900'}`
      }`}
    >
      <div
        role="gridcell"
        className={grid ? 'absolute top-4 left-4 z-10' : undefined}
      >
        {tick}
      </div>
      {grid ? (
        <>
          <div
            role="gridcell"
            className="grid aspect-[4/3] place-items-center rounded-lg bg-mist"
          >
            <FileTile
              name={f.name}
              isDir={f.isDir}
              shared={!!mounted}
              vault={mounted?.encrypted}
              className="size-16"
            />
          </div>
          <div role="gridcell" className="min-w-0 px-1 pt-2 pb-1">
            <div className="flex items-center gap-2">
              <div className="min-w-0 text-sm">{name}</div>
              {badge}
            </div>
            <p className="truncate text-[13px] text-gray-500 tabular-nums">
              {[size, when && ago(when)].filter(Boolean).join(' · ') ||
                '\u00a0'}
            </p>
          </div>
          <div role="gridcell" className="absolute top-2 right-2">
            {more}
          </div>
        </>
      ) : (
        <>
          <div role="gridcell" className="flex min-w-0 items-center gap-3">
            <FileTile
              name={f.name}
              isDir={f.isDir}
              shared={!!mounted}
              vault={mounted?.encrypted}
              className="size-10 shrink-0"
            />
            <div className="min-w-0">
              <div className="flex items-center gap-2">
                <div className="min-w-0">{name}</div>
                {badge}
              </div>
              <p className="truncate text-[13px] text-gray-500 tabular-nums md:hidden">
                {[size, when && ago(when)].filter(Boolean).join(' · ')}
              </p>
            </div>
          </div>
          <div
            role="gridcell"
            title={when?.toLocaleString()}
            className="hidden text-sm text-gray-500 tabular-nums md:block"
          >
            {when && ago(when)}
          </div>
          <div
            role="gridcell"
            className="hidden text-right text-sm text-gray-500 tabular-nums md:block"
          >
            {size || '—'}
          </div>
          <div role="gridcell" className="-mr-1 justify-self-end">
            {more}
          </div>
        </>
      )}
    </motion.li>
  )
}
