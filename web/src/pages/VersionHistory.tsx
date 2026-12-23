import { timestampDate } from '@bufbuild/protobuf/wkt'
import { useMutation, useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { errorText, files, queryClient } from '../api'
import { ago, fmtBytes } from '../format'
import type { FileInfo } from '../gen/syncvault/v1/files_pb'
import { X } from 'lucide-react'
import { Button } from '../components/button'
import { Badge } from '../components/feedback'
import { Skeleton } from '../components/skeleton'
import { ErrorText, Modal } from '../ui'
import { downloadFile } from '../upload/download'

const originLabel: Record<string, string> = {
  restore: 'Restored',
  conflict: 'Conflict',
}

/** Side panel listing a file's versions (desktop: right drawer, phone: full screen). */
export default function VersionHistory({
  file,
  readOnly = false,
  onClose,
}: {
  file: FileInfo
  readOnly?: boolean
  onClose: () => void
}) {
  const q = useQuery({
    queryKey: ['versions', file.id],
    queryFn: () => files.listVersions({ fileId: file.id }),
  })
  const [confirming, setConfirming] = useState<bigint | null>(null)
  const restore = useMutation({
    mutationFn: (versionNo: bigint) =>
      files.restoreVersion({
        fileId: file.id,
        versionNo,
        idempotencyKey: crypto.randomUUID(),
      }),
    onSuccess: () => {
      setConfirming(null)
      queryClient.invalidateQueries({ queryKey: ['versions', file.id] })
      queryClient.invalidateQueries({ queryKey: ['folder'] })
    },
  })
  const download = useMutation({
    mutationFn: (versionNo: bigint) => downloadFile(file.id, versionNo),
  })
  const versions = q.data?.versions ?? []

  return (
    <Modal
      open
      onClose={onClose}
      title={`Version history: ${file.name}`}
      className="m-0 ml-auto h-full max-h-none w-full max-w-none overflow-y-auto border-l border-gray-200 p-6 sm:w-96 [&>h2]:mb-4 [&>h2]:pr-10 [&>h2]:text-lg [&>h2]:break-words"
    >
      <Button
        variant="ghost"
        size="icon"
        aria-label="Close"
        title="Close"
        className="absolute top-4 right-4"
        onClick={onClose}
      >
        <X aria-hidden="true" />
      </Button>
      <ErrorText>
        {(q.error && errorText(q.error)) ||
          (restore.error && errorText(restore.error)) ||
          (download.error && errorText(download.error))}
      </ErrorText>
      {q.isPending ? (
        <div role="status" className="flex flex-col gap-4">
          <span className="sr-only">Loading…</span>
          {[0, 1, 2].map((i) => (
            <Skeleton key={i} className="h-16" />
          ))}
        </div>
      ) : (
        <ol
          aria-label="Versions"
          className="ml-1.5 border-l border-gray-200 dark:border-gray-800"
        >
          {versions.map((v, i) => (
            <li
              key={String(v.versionNo)}
              aria-label={`Version ${v.versionNo}`}
              className="relative pb-6 pl-5 text-sm"
            >
              <span
                aria-hidden="true"
                className={`absolute top-1 -left-[5.5px] size-2.5 rounded-[2px] ${i === 0 ? 'bg-marigold' : 'bg-gray-400 dark:bg-gray-600'}`}
              />
              <div className="mb-1 flex flex-wrap items-center gap-2">
                <span className="font-semibold">
                  Version {String(v.versionNo)}
                </span>
                {i === 0 && <Badge tone="accent">Current</Badge>}
                {originLabel[v.origin] && (
                  <Badge>{originLabel[v.origin]}</Badge>
                )}
              </div>
              <p className="text-[13px] text-gray-500 tabular-nums">
                {fmtBytes(Number(v.size))}
                {v.deviceName && ` · ${v.deviceName}`}
                {v.createdAt && ` · ${ago(timestampDate(v.createdAt))}`}
              </p>
              <div className="mt-3 flex flex-wrap gap-2">
                <Button
                  variant="outline"
                  size="sm"
                  disabled={download.isPending}
                  aria-label={`Download version ${v.versionNo}`}
                  onClick={() => download.mutate(v.versionNo)}
                >
                  Download
                </Button>
                {i > 0 &&
                  !readOnly &&
                  (confirming === v.versionNo ? (
                    <>
                      <Button
                        size="sm"
                        pending={restore.isPending}
                        onClick={() => restore.mutate(v.versionNo)}
                      >
                        {restore.isPending ? 'Restoring…' : 'Confirm restore'}
                      </Button>
                      <Button
                        variant="ghost"
                        size="sm"
                        onClick={() => setConfirming(null)}
                      >
                        Cancel
                      </Button>
                    </>
                  ) : (
                    <Button
                      variant="outline"
                      size="sm"
                      aria-label={`Restore version ${v.versionNo}`}
                      onClick={() => setConfirming(v.versionNo)}
                    >
                      Restore this version
                    </Button>
                  ))}
              </div>
              {confirming === v.versionNo && (
                <p className="mt-2 text-gray-600 dark:text-gray-300">
                  This saves version {String(v.versionNo)} as a new current
                  version. Nothing is lost.
                </p>
              )}
            </li>
          ))}
        </ol>
      )}
    </Modal>
  )
}
