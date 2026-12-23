import {
  Archive,
  File,
  FileAudio,
  FileCode,
  FileImage,
  FileSpreadsheet,
  FileText,
  FileVideo,
  Folder,
  FolderLock,
  FolderSymlink,
  type LucideIcon,
} from 'lucide-react'
import { twMerge } from 'tailwind-merge'

// Icon and tile fill by extension.
const byExt: Record<string, [LucideIcon, string]> = {}
const add = (icon: LucideIcon, tile: string, exts: string) =>
  exts.split(' ').forEach((e) => (byExt[e] = [icon, tile]))
add(FileImage, 'bg-tile-image', 'png jpg jpeg gif webp svg heic avif bmp tiff')
add(FileVideo, 'bg-tile-media', 'mp4 mov mkv webm avi m4v')
add(FileAudio, 'bg-tile-media', 'mp3 wav flac m4a ogg aac')
add(FileSpreadsheet, 'bg-tile-sheet', 'xlsx xls csv ods numbers')
add(FileText, 'bg-tile-doc', 'pdf doc docx txt md rtf odt pages ppt pptx key')
add(Archive, 'bg-tile-archive', 'zip tar gz tgz 7z rar bz2 xz iso')
add(
  FileCode,
  'bg-tile-other',
  'js ts tsx jsx go py rs java c h cpp json yaml yml toml sh html css sql',
)

type Props = {
  name: string
  isDir?: boolean
  shared?: boolean
  vault?: boolean
  className?: string
}

function look({ name, isDir, shared, vault }: Props): [LucideIcon, string] {
  if (isDir) {
    const folder = vault ? FolderLock : shared ? FolderSymlink : Folder
    return [folder, 'bg-tile-folder']
  }
  return byExt[name.split('.').pop()!.toLowerCase()] ?? [File, 'bg-tile-other']
}

/** An icon for a file by its name, or a folder (shared: a share mounted here; vault: an encrypted vault). */
export function FileIcon(props: Props) {
  const [Icon] = look(props)
  return (
    <Icon
      aria-hidden="true"
      strokeWidth={1.75}
      className={twMerge(
        'size-5 shrink-0',
        props.isDir ? 'text-blue-600 dark:text-blue-400' : 'text-gray-500',
        props.className,
      )}
    />
  )
}

/** The same icon in ink on a solid type-coloured tile with its top-right corner cut. */
export function FileTile(props: Props) {
  const [Icon, tile] = look(props)
  return (
    <span
      aria-hidden="true"
      className={twMerge(
        'grid size-10 shrink-0 place-items-center rounded-[3px] text-on-tile [clip-path:polygon(0_0,70%_0,100%_30%,100%_100%,0_100%)]',
        tile,
        props.className,
      )}
    >
      <Icon strokeWidth={1.75} className="size-1/2" />
    </span>
  )
}
