import { link } from '../ui'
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
    <section
      aria-label="Uploads"
      className="mb-4 rounded-lg border border-gray-200 p-3 dark:border-gray-800"
    >
      <div className="mb-2 flex items-center gap-3 text-sm">
        <span className="font-medium">
          {running
            ? `Uploading ${running} of ${jobs.length}`
            : 'Uploads finished'}
        </span>
        <progress
          aria-label="All uploads"
          className="h-2 flex-1"
          max={size || 1}
          value={size ? sent : 1}
        />
        {!running && (
          <button className={link} onClick={clearFinished}>
            Clear
          </button>
        )}
      </div>
      <ul className="flex flex-col gap-2">
        {jobs.map((j) => (
          <li key={j.id} className="text-sm">
            <div className="flex items-center gap-2">
              <span className="min-w-0 flex-1 truncate">{j.name}</span>
              <span className="text-gray-500">{fmtBytes(j.size)}</span>
              <span role="status" className="w-24 text-right">
                {label[j.status]}
              </span>
              {active(j) && (
                <button
                  className={link}
                  aria-label={`Cancel upload of ${j.name}`}
                  onClick={() => cancelUpload(j.id)}
                >
                  Cancel
                </button>
              )}
            </div>
            <progress
              aria-label={`Upload of ${j.name}`}
              className="h-1.5 w-full"
              max={j.size || 1}
              value={j.size ? j.sent : j.status === 'done' ? 1 : 0}
            />
            {j.error && (
              <p role="alert" className="text-red-600 dark:text-red-400">
                {j.error}
              </p>
            )}
            {j.savedAs && (
              <p role="status" className="text-amber-700 dark:text-amber-400">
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
