import {
  Download,
  FolderInput,
  History,
  Link2,
  Pencil,
  Share2,
  Trash2,
  Upload,
  type LucideIcon,
} from 'lucide-react'
import type { FileInfo } from '../gen/syncvault/v1/files_pb'
import type { SharedFolder } from '../gen/syncvault/v1/share_pb'

export type Dialog =
  | { kind: 'new' }
  | { kind: 'vault' }
  | { kind: 'unlock' }
  | { kind: 'rename'; item: FileInfo }
  | { kind: 'move'; items: FileInfo[] }
  | { kind: 'delete'; items: FileInfo[] }
  | { kind: 'history'; item: FileInfo }
  | { kind: 'share'; item: FileInfo }
  | { kind: 'link'; item: FileInfo }

export type FileAction = {
  key: string
  label: string
  icon: LucideIcon
  run: () => void
  busy?: boolean
  danger?: boolean
}

export type ActionContext = {
  ns: string
  shares: SharedFolder[]
  share?: SharedFolder
  readOnly: boolean
  demo: boolean
  open: (d: Dialog) => void
  download: (id: string) => void
  downloading: boolean
  pickVersion: () => void
}

/** What can be done with these items, in the order the selection bar and a row's menu show them. */
export function fileActions(items: FileInfo[], c: ActionContext): FileAction[] {
  const [one] = items
  const single = items.length === 1
  const mountOf = single
    ? c.shares.find((s) => s.mountId === one.id)
    : undefined
  const list: (FileAction | false)[] = [
    single &&
      one.isDir &&
      !c.demo &&
      (!c.ns || !!mountOf) && {
        key: 'share',
        label: 'Share',
        icon: Share2,
        run: () => c.open({ kind: 'share', item: one }),
      },
    single &&
      !c.readOnly &&
      !c.share?.encrypted &&
      !mountOf?.encrypted && {
        key: 'link',
        label: 'Get link',
        icon: Link2,
        run: () => c.open({ kind: 'link', item: one }),
      },
    single &&
      !c.readOnly && {
        key: 'rename',
        label: 'Rename',
        icon: Pencil,
        run: () => c.open({ kind: 'rename', item: one }),
      },
    !c.readOnly && {
      key: 'move',
      label: 'Move',
      icon: FolderInput,
      run: () => c.open({ kind: 'move', items }),
    },
    single &&
      !one.isDir && {
        key: 'download',
        label: c.downloading ? 'Downloading…' : 'Download',
        icon: Download,
        busy: c.downloading,
        run: () => c.download(one.id),
      },
    single &&
      !one.isDir && {
        key: 'history',
        label: 'Version history',
        icon: History,
        run: () => c.open({ kind: 'history', item: one }),
      },
    single &&
      !one.isDir &&
      !c.readOnly && {
        key: 'version',
        label: 'Upload new version',
        icon: Upload,
        run: c.pickVersion,
      },
    !c.readOnly && {
      key: 'delete',
      label: 'Delete',
      icon: Trash2,
      danger: true,
      run: () => c.open({ kind: 'delete', items }),
    },
  ]
  return list.filter((a) => !!a)
}
