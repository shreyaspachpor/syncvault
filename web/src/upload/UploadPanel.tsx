import { Button } from '../components/button'
import { FileTile } from '../components/file-icon'
import { Blocks, Progress, SuccessTick } from '../components/feedback'
import { fmtBytes } from '../format'
import { cancelUpload, clearFinished, useUploads, type Job } from './uploads'

const active = (j: Job) =>
  j.status === 'hashing' ||
  j.status === 'uploading' ||
  j.status === 'committing'

const label: Record<Job['status'], string> = {
  hashing: 'Preparing…',
  uploading: 'Uploading…',
  committing: 'Saving…',
  done: 'Uploaded',
  error: 'Failed',
  cancelled: 'Cancelled',
}

export default function UploadPanel() {
  const jobs = useUploads()
  if (!jobs.length) return null
  const size = jobs.reduce((n, j) => n + j.size, 0)
  const sent = jobs.reduce((n, j) => n + j.sent, 0)
  const running = jobs.filter(active).length
  return (
    <section aria-label="Uploads" className="mb-4 rounded-xl bg-mist p-4">
      <div className="mb-3 flex items-center gap-3 text-sm">
        <span className="font-medium">
          {running
            ? `Uploading ${running} of ${jobs.length}`
            : 'Uploads finished'}
        </span>
        <Progress
          label="All uploads"
          value={size ? sent : 1}
          max={size || 1}
          className="flex-1 bg-white dark:bg-gray-950"
        />
        {!running && (
          <Button
            variant="ghost"
            size="sm"
            className="hover:bg-white dark:hover:bg-gray-700"
            onClick={clearFinished}
          >
            Clear
          </Button>
        )}
      </div>
      <ul className="flex max-h-64 flex-col gap-3 overflow-y-auto">
        {jobs.map((j) => (
          <li key={j.id} className="text-sm">
            <div className="mb-1.5 flex items-center gap-2.5">
              <FileTile name={j.name} className="size-8 shrink-0" />
              <span className="min-w-0 flex-1 truncate">{j.name}</span>
              <span className="text-[13px] text-gray-600 tabular-nums dark:text-gray-300">
                {fmtBytes(j.size)}
              </span>
              <span
                role="status"
                className="flex w-24 items-center justify-end gap-1 text-right text-[13px] text-gray-600 dark:text-gray-300"
              >
                {j.status === 'done' && (
                  <SuccessTick className="size-3.5 text-blue-600 dark:text-blue-400" />
                )}
                {label[j.status]}
              </span>
              {active(j) && (
                <Button
                  variant="ghost"
                  size="xs"
                  className="hover:bg-white dark:hover:bg-gray-700"
                  aria-label={`Cancel upload of ${j.name}`}
                  onClick={() => cancelUpload(j.id)}
                >
                  Cancel
                </Button>
              )}
            </div>
            <Blocks
              label={`Upload of ${j.name}`}
              value={j.size ? j.sent : j.status === 'done' ? 1 : 0}
              max={j.size || 1}
              className="text-primary dark:text-blue-300"
            />
            {j.error && (
              <p role="alert" className="mt-1 text-red-600 dark:text-red-400">
                {j.error}
              </p>
            )}
            {j.savedAs && (
              <p
                role="status"
                className="mt-1 text-amber-800 dark:text-amber-400"
              >
                A file with this name already exists, so it was saved as “
                {j.savedAs}”.
              </p>
            )}
          </li>
        ))}
      </ul>
    </section>
  )
}
