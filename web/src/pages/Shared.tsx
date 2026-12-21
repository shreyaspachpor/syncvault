import { useMutation, useQuery } from '@tanstack/react-query'
import { Link } from 'react-router'
import { errorText, queryClient, sharedQuery, shares } from '../api'
import { Button } from '../components/button'
import { ErrorText, link } from '../ui'

/** Folders other people shared with the caller. */
export default function Shared() {
  const q = useQuery(sharedQuery)
  const leave = useMutation({
    mutationFn: (namespaceId: string) => shares.leaveShare({ namespaceId }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['shared'] })
      queryClient.invalidateQueries({ queryKey: ['folder'] })
    },
  })
  const folders = q.data?.folders.filter((f) => f.role !== 'owner') ?? []
  return (
    <div>
      <h1 className="mb-4 text-2xl font-bold">Shared with me</h1>
      <ErrorText>
        {(q.error && errorText(q.error)) ||
          (leave.error && errorText(leave.error))}
      </ErrorText>
      {q.isPending ? (
        <p role="status">Loading…</p>
      ) : folders.length === 0 ? (
        <p className="rounded-lg border border-dashed border-gray-300 p-8 text-center text-gray-500 dark:border-gray-700">
          Nothing has been shared with you yet.
        </p>
      ) : (
        <ul className="divide-y divide-gray-200 rounded-lg border border-gray-200 dark:divide-gray-800 dark:border-gray-800">
          {folders.map((f) => (
            <li
              key={f.namespaceId}
              aria-label={f.mountName}
              className="flex flex-wrap items-center gap-3 p-3"
            >
              <span aria-hidden="true">📁</span>
              <span className="min-w-0 flex-1">
                <Link to={`/f/${f.mountId}`} className={`${link} font-medium`}>
                  {f.mountName}
                </Link>
                <span className="block text-sm text-gray-500">
                  From {f.ownerDisplayName} · {f.role}
                </span>
              </span>
              <Button
                variant="outline"
                disabled={leave.isPending}
                onClick={() => leave.mutate(f.namespaceId)}
              >
                Leave
              </Button>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}
