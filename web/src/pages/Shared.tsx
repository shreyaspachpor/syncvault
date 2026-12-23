import { useMutation, useQuery } from '@tanstack/react-query'
import { Users } from 'lucide-react'
import { Link } from 'react-router'
import { errorText, queryClient, sharedQuery, shares, useDemo } from '../api'
import { Button } from '../components/button'
import { Badge, EmptyState, PageHeader } from '../components/feedback'
import { FileTile } from '../components/file-icon'
import { List, ListSkeleton } from '../components/list'
import { ErrorText } from '../ui'

/** Folders other people shared with the caller. */
export default function Shared() {
  const demo = useDemo()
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
      <PageHeader
        title="Shared with me"
        description="Folders other people have given you access to."
      />
      <div className="-my-2">
        <ErrorText>
          {(q.error && errorText(q.error)) ||
            (leave.error && errorText(leave.error))}
        </ErrorText>
      </div>
      {q.isPending ? (
        <ListSkeleton />
      ) : folders.length === 0 ? (
        <EmptyState icon={Users}>
          Nothing has been shared with you yet. When someone invites you to a
          folder it shows up here.
        </EmptyState>
      ) : (
        <List>
          {folders.map((f) => (
            <li
              key={f.namespaceId}
              aria-label={f.mountName}
              className="flex items-center gap-3 px-4 py-3 hover:bg-accent/60"
            >
              <FileTile
                name={f.mountName}
                isDir
                shared={!f.encrypted}
                vault={f.encrypted}
              />
              <span className="min-w-0 flex-1">
                <Link
                  to={`/f/${f.mountId}`}
                  className="block truncate rounded font-medium outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring"
                >
                  {f.mountName}
                </Link>
                <span className="block truncate text-[13px] text-gray-500">
                  From {f.ownerDisplayName}
                </span>
              </span>
              <Badge className="capitalize">{f.role}</Badge>
              {!demo && (
                <Button
                  variant="ghost"
                  size="sm"
                  disabled={leave.isPending}
                  onClick={() => leave.mutate(f.namespaceId)}
                >
                  Leave
                </Button>
              )}
            </li>
          ))}
        </List>
      )}
    </div>
  )
}
