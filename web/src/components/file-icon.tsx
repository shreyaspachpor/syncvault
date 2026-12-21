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

const byExt: Record<string, LucideIcon> = {}
const add = (icon: LucideIcon, exts: string) =>
  exts.split(' ').forEach((e) => (byExt[e] = icon))
add(FileImage, 'png jpg jpeg gif webp svg heic avif bmp tiff')
add(FileVideo, 'mp4 mov mkv webm avi m4v')
add(FileAudio, 'mp3 wav flac m4a ogg aac')
add(FileSpreadsheet, 'xlsx xls csv ods numbers')
add(FileText, 'pdf doc docx txt md rtf odt pages ppt pptx key')
add(Archive, 'zip tar gz tgz 7z rar bz2 xz iso')
add(
  FileCode,
  'js ts tsx jsx go py rs java c h cpp json yaml yml toml sh html css sql',
)

/** An icon for a file by its name, or a folder (shared: a share mounted here; vault: an encrypted vault). */
export function FileIcon({
  name,
  isDir,
  shared,
  vault,
  className,
}: {
  name: string
  isDir?: boolean
  shared?: boolean
  vault?: boolean
  className?: string
}) {
  const Icon = isDir
    ? vault
      ? FolderLock
      : shared
        ? FolderSymlink
        : Folder
    : (byExt[name.split('.').pop()!.toLowerCase()] ?? File)
  return (
    <Icon
      aria-hidden="true"
      strokeWidth={1.75}
      className={twMerge(
        'size-5 shrink-0',
        isDir ? 'text-blue-600 dark:text-blue-400' : 'text-gray-500',
        className,
      )}
    />
  )
}
