import { timestampDate } from '@bufbuild/protobuf/wkt'
import { useMutation, useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { errorText, files, queryClient } from '../api'
import { ago, fmtBytes } from '../format'
import type { FileInfo } from '../gen/syncvault/v1/files_pb'
import { Button } from '../components/button'
import { ErrorText, Modal, link } from '../ui'
import { downloadFile } from '../upload/download'

const badge = 'rounded px-1.5 py-0.5 text-xs font-medium'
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
      className="m-0 ml-auto h-full max-h-none w-full max-w-none overflow-y-auto border-l border-gray-200 p-6 sm:w-96"
    >
      <button className={`${link} mb-4`} onClick={onClose}>
        Close
      </button>
      <ErrorText>
        {(q.error && errorText(q.error)) ||
          (restore.error && errorText(restore.error)) ||
          (download.error && errorText(download.error))}
      </ErrorText>
      {q.isPending ? (
        <p role="status">Loading…</p>
      ) : (
        <ol aria-label="Versions" className="flex flex-col gap-3">
          {versions.map((v, i) => (
            <li
              key={String(v.versionNo)}
              aria-label={`Version ${v.versionNo}`}
              className="rounded-lg border border-gray-200 p-3 text-sm dark:border-gray-800"
            >
              <div className="mb-1 flex flex-wrap items-center gap-2">
                <span className="font-medium">
                  Version {String(v.versionNo)}
                </span>
                {i === 0 && (
                  <span
                    className={`${badge} bg-green-100 text-green-800 dark:bg-green-950 dark:text-green-300`}
                  >
                    Current
                  </span>
                )}
                {originLabel[v.origin] && (
                  <span
                    className={`${badge} bg-gray-100 text-gray-700 dark:bg-gray-800 dark:text-gray-300`}
                  >
                    {originLabel[v.origin]}
                  </span>
                )}
              </div>
              <p className="text-gray-500">
                {fmtBytes(Number(v.size))}
                {v.deviceName && ` · ${v.deviceName}`}
                {v.createdAt && ` · ${ago(timestampDate(v.createdAt))}`}
              </p>
              <div className="mt-2 flex flex-wrap gap-2">
                <Button
                  variant="outline"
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
                        variant="destructive"
                        disabled={restore.isPending}
                        onClick={() => restore.mutate(v.versionNo)}
                      >
                        {restore.isPending ? 'Restoring…' : 'Confirm restore'}
                      </Button>
                      <Button
                        variant="outline"
                        onClick={() => setConfirming(null)}
                      >
                        Cancel
                      </Button>
                    </>
                  ) : (
                    <Button
                      variant="outline"
                      aria-label={`Restore version ${v.versionNo}`}
                      onClick={() => setConfirming(v.versionNo)}
                    >
                      Restore this version
                    </Button>
                  ))}
              </div>
              {confirming === v.versionNo && (
                <p className="mt-2 text-gray-600 dark:text-gray-400">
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
