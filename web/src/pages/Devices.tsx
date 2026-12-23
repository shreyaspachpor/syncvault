import { timestampDate } from '@bufbuild/protobuf/wkt'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  Globe,
  Laptop,
  Monitor,
  Smartphone,
  type LucideIcon,
} from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { clearSession, devices, errorText, queryClient, useDemo } from '../api'
import type { Device } from '../gen/syncvault/v1/device_pb'
import { Button } from '../components/button'
import { Badge, PageHeader } from '../components/feedback'
import { List, ListSkeleton } from '../components/list'
import { ErrorText, input, Modal } from '../ui'
import { ago } from '../format'

const platforms: Record<string, string> = {
  web: 'Web browser',
  windows: 'Windows',
  macos: 'macOS',
  linux: 'Linux',
  android: 'Android',
  ios: 'iOS',
}

const kindIcon: Record<string, LucideIcon> = {
  web: Globe,
  windows: Monitor,
  linux: Monitor,
  macos: Laptop,
  android: Smartphone,
  ios: Smartphone,
}

export default function Devices() {
  const demo = useDemo()
  const list = useQuery({
    queryKey: ['devices'],
    queryFn: async () => (await devices.listDevices({})).devices,
  })
  const [editing, setEditing] = useState<{ id: string; name: string } | null>(
    null,
  )
  const [target, setTarget] = useState<Device | null>(null)

  const rename = useMutation({
    mutationFn: (v: { id: string; name: string }) =>
      devices.renameDevice({ deviceId: v.id, name: v.name.trim() }),
    onSuccess: () => {
      setEditing(null)
      queryClient.invalidateQueries({ queryKey: ['devices'] })
    },
  })
  const revoke = useMutation({
    mutationFn: (d: Device) => devices.revokeDevice({ deviceId: d.id }),
    onSuccess: (_, d) => {
      setTarget(null)
      if (d.current) return clearSession(true)
      queryClient.invalidateQueries({ queryKey: ['devices'] })
    },
  })

  function save(e: FormEvent) {
    e.preventDefault()
    if (editing) rename.mutate(editing)
  }

  return (
    <>
      <PageHeader
        title="Devices"
        description="Browsers and computers signed in to your account."
      />
      <div className="-my-2">
        <ErrorText>
          {(list.error && errorText(list.error)) ||
            (rename.error && errorText(rename.error))}
        </ErrorText>
      </div>
      {list.isPending ? (
        <ListSkeleton />
      ) : (
        <List>
          {list.data?.map((d) => {
            const Icon = kindIcon[d.platform] ?? Laptop
            return (
              <li
                key={d.id}
                className="flex flex-wrap items-center gap-x-3 gap-y-2 px-4 py-3.5"
              >
                <span className="grid size-10 shrink-0 place-items-center bg-mist text-gray-600 rounded-[3px] [clip-path:polygon(0_0,70%_0,100%_30%,100%_100%,0_100%)] dark:text-gray-300">
                  <Icon
                    aria-hidden="true"
                    className="size-5"
                    strokeWidth={1.75}
                  />
                </span>
                {editing?.id === d.id ? (
                  <form
                    onSubmit={save}
                    className="flex min-w-0 flex-1 flex-wrap gap-2"
                  >
                    <label className="sr-only" htmlFor={`name-${d.id}`}>
                      Device name
                    </label>
                    <input
                      id={`name-${d.id}`}
                      className={`${input} min-w-40 flex-1`}
                      required
                      maxLength={100}
                      autoFocus
                      value={editing.name}
                      onChange={(e) =>
                        setEditing({ id: d.id, name: e.target.value })
                      }
                    />
                    <Button type="submit" pending={rename.isPending}>
                      Save
                    </Button>
                    <Button
                      type="button"
                      variant="outline"
                      onClick={() => setEditing(null)}
                    >
                      Cancel
                    </Button>
                  </form>
                ) : (
                  <>
                    <div className="min-w-0 flex-1 basis-48">
                      <p className="flex flex-wrap items-center gap-2 font-medium">
                        <span className="truncate">{d.name}</span>
                        {d.current && <Badge tone="accent">This device</Badge>}
                      </p>
                      <p className="text-[13px] text-gray-500">
                        {platforms[d.platform] ?? d.platform}
                        {d.lastSeenAt &&
                          ` · last seen ${ago(timestampDate(d.lastSeenAt))}`}
                      </p>
                    </div>
                    {!demo && (
                      <div className="ml-auto flex gap-1">
                        <Button
                          variant="ghost"
                          size="sm"
                          aria-label={`Rename ${d.name}`}
                          onClick={() => {
                            rename.reset()
                            setEditing({ id: d.id, name: d.name })
                          }}
                        >
                          Rename
                        </Button>
                        <Button
                          variant="ghost"
                          size="sm"
                          className="text-red-700 hover:bg-red-600/10 hover:text-red-700 dark:text-red-400 dark:hover:text-red-400"
                          aria-label={`Revoke ${d.name}`}
                          onClick={() => {
                            revoke.reset()
                            setTarget(d)
                          }}
                        >
                          Revoke
                        </Button>
                      </div>
                    )}
                  </>
                )}
              </li>
            )
          })}
        </List>
      )}

      <Modal
        open={!!target}
        onClose={() => setTarget(null)}
        title={`Revoke ${target?.name ?? ''}?`}
      >
        <p className="mb-2 text-sm">
          {target?.current
            ? 'This is the device you are using. You will be signed out.'
            : 'It will be signed out and must sign in again to sync.'}
        </p>
        <div className="-my-2">
          <ErrorText>{revoke.error && errorText(revoke.error)}</ErrorText>
        </div>
        <div className="mt-2 flex justify-end gap-2">
          <Button variant="outline" onClick={() => setTarget(null)}>
            Cancel
          </Button>
          <Button
            variant="destructive"
            pending={revoke.isPending}
            onClick={() => target && revoke.mutate(target)}
          >
            Revoke device
          </Button>
        </div>
      </Modal>
    </>
  )
}
