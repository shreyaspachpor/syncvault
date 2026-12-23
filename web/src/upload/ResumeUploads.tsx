import { useEffect, useState } from 'react'
import { uploads } from '../api'
import { fmtBytes } from '../format'
import { RotateCcw } from 'lucide-react'
import { Button, buttonVariants } from '../components/button'
import { FileTile } from '../components/file-icon'
import { dropPending, listPending, type Pending } from './pending'
import { activeSessions, resumeUpload, useUploads } from './uploads'

/** Offers to resume uploads that a reload or crash interrupted. */
export default function ResumeUploads() {
  const jobs = useUploads()
  const [pending, setPending] = useState<Pending[]>([])
  useEffect(() => {
    listPending().then((all) =>
      setPending(all.filter((p) => !activeSessions.has(p.sessionId))),
    )
  }, [jobs])
  if (!pending.length) return null

  async function discard(p: Pending) {
    await uploads.abortUpload({ sessionId: p.sessionId }).catch(() => {})
    await dropPending(p.sessionId)
    setPending((ps) => ps.filter((x) => x.sessionId !== p.sessionId))
  }

  return (
    <section
      aria-label="Interrupted uploads"
      className="mb-4 rounded-xl bg-mist p-4"
    >
      <h2 className="flex items-center gap-2 font-semibold">
        <RotateCcw
          aria-hidden="true"
          className="size-4 text-blue-600 dark:text-blue-400"
        />
        Resume {pending.length} interrupted upload
        {pending.length === 1 ? '' : 's'}
      </h2>
      <p className="mt-1 mb-3 text-sm text-gray-600 dark:text-gray-300">
        Your browser can’t reopen files by itself: pick the same file again and
        only the parts that didn’t arrive are sent.
      </p>
      <ul className="flex flex-col gap-2">
        {pending.map((p) => (
          <li key={p.sessionId} className="flex items-center gap-2.5 text-sm">
            <FileTile name={p.name} className="size-8 shrink-0" />
            <span className="min-w-0 flex-1 truncate">{p.name}</span>
            <span className="text-[13px] text-gray-600 tabular-nums dark:text-gray-300">
              {fmtBytes(p.size)}
            </span>
            <label
              className={buttonVariants({
                variant: 'outline',
                size: 'sm',
                className:
                  'cursor-pointer bg-white has-[:focus-visible]:ring-[3px] has-[:focus-visible]:ring-ring dark:bg-gray-900',
              })}
            >
              Resume
              <input
                type="file"
                className="sr-only"
                aria-label={`Choose ${p.name} to resume`}
                onChange={(e) => {
                  const f = e.target.files?.[0]
                  e.target.value = ''
                  if (f) resumeUpload(p, f)
                }}
              />
            </label>
            <Button
              variant="ghost"
              size="sm"
              className="hover:bg-white dark:hover:bg-gray-700"
              aria-label={`Discard upload of ${p.name}`}
              onClick={() => discard(p)}
            >
              Discard
            </Button>
          </li>
        ))}
      </ul>
    </section>
  )
}
