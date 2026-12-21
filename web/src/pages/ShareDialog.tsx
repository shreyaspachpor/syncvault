import { useMutation, useQuery } from '@tanstack/react-query'
import { Lock } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { useNavigate } from 'react-router'
import { errorText, queryClient, reasonOf, shares, useSession } from '../api'
import { ErrorReason } from '../gen/syncvault/v1/errors_pb'
import { grantAccess, removeVaultMember, rotateVault } from '../crypto/keys'
import type { FileInfo } from '../gen/syncvault/v1/files_pb'
import type { SharedFolder } from '../gen/syncvault/v1/share_pb'
import { Button } from '../components/button'
import { DialogFooter } from '../components/dialog-footer'
import { SuccessTick } from '../components/feedback'
import { ErrorText, Field, Modal, Select } from '../ui'

const refresh = () => {
  for (const key of ['shared', 'members', 'folder'])
    queryClient.invalidateQueries({ queryKey: [key] })
}

/** Invite people to a folder (owner) or see who it's shared with and leave (member). */
export default function ShareDialog({
  folder,
  share,
  onClose,
}: {
  folder: FileInfo
  share?: SharedFolder
  onClose: () => void
}) {
  const session = useSession()
  const me = session.status === 'signedIn' ? session.userId : ''
  const navigate = useNavigate()
  const owner = !share || share.role === 'owner'
  const [created, setCreated] = useState('')
  const ns = share?.namespaceId || created
  const [email, setEmail] = useState('')
  const [invited, setInvited] = useState('')
  const [role, setRole] = useState('viewer')

  const members = useQuery({
    queryKey: ['members', ns],
    queryFn: () => shares.listMembers({ namespaceId: ns }),
    enabled: !!ns,
  })
  const invite = useMutation({
    mutationFn: async () => {
      // A vault's key is sealed to the invitee in this browser first; the server can't do it.
      for (let attempt = 0; ; attempt++) {
        if (share?.encrypted) await grantAccess(ns, email.trim())
        try {
          return await shares.shareFolder({
            folderId: folder.id,
            invites: [{ email: email.trim(), role }],
            idempotencyKey: crypto.randomUUID(),
          })
        } catch (e) {
          // The key was rotated between sealing and inviting: seal the new key and invite again.
          if (attempt >= 3 || reasonOf(e) !== ErrorReason.STALE_KEY_EPOCH)
            throw e
        }
      }
    },
    onSuccess: (res) => {
      setCreated(res.namespaceId)
      setInvited(email.trim())
      setEmail('')
      refresh()
    },
  })
  const change = useMutation({
    mutationFn: (m: { userId: string; role: string }) =>
      shares.updateMemberRole({ namespaceId: ns, ...m }),
    onSuccess: refresh,
  })
  // Removing someone from a vault also rotates its key, so they cannot decrypt anything uploaded afterwards.
  const remove = useMutation({
    mutationFn: async (userId: string) => {
      if (share?.encrypted) await removeVaultMember(ns, userId)
      else await shares.removeMember({ namespaceId: ns, userId })
    },
    onSuccess: refresh,
  })
  const rotate = useMutation({ mutationFn: () => rotateVault(ns) })
  const leave = useMutation({
    mutationFn: () => shares.leaveShare({ namespaceId: ns }),
    onSuccess: () => {
      refresh()
      onClose()
      navigate('/')
    },
  })
  const err =
    invite.error ?? change.error ?? remove.error ?? leave.error ?? rotate.error

  function submit(e: FormEvent) {
    e.preventDefault()
    invite.mutate()
  }

  return (
    <Modal open onClose={onClose} title={`Share ${folder.name}`}>
      {share?.encrypted && (
        <div className="mb-4 flex gap-2.5 rounded-lg bg-blue-50 p-3 text-sm text-blue-900 dark:bg-blue-950 dark:text-blue-100">
          <Lock aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          <p>
            This is an encrypted vault. Invitees must have set up encryption
            (Settings) first; the vault key is sealed to them here, in your
            browser. Removing someone also rotates the vault key, so they cannot
            read files added afterwards. Files they could already open stay
            readable to them: that cannot be taken back.
          </p>
        </div>
      )}
      {owner && (
        <form onSubmit={submit} className="mb-5 flex flex-col gap-3">
          <Field
            label="Email"
            type="email"
            required
            autoFocus
            value={email}
            onChange={(e) => setEmail(e.target.value)}
          />
          <div className="flex items-end gap-2">
            <label className="flex flex-1 flex-col gap-1.5 text-sm font-medium">
              Role
              <Select value={role} onChange={(e) => setRole(e.target.value)}>
                <option value="viewer">Viewer (can view and download)</option>
                <option value="editor">Editor (can change files)</option>
              </Select>
            </label>
            <Button
              type="submit"
              pending={invite.isPending}
              className="h-10 pointer-coarse:h-11"
            >
              Invite
            </Button>
          </div>
          {invited && !email && (
            <p
              role="status"
              className="flex items-center gap-1.5 text-sm text-blue-700 dark:text-blue-300"
            >
              <SuccessTick />
              Invited {invited}
            </p>
          )}
        </form>
      )}

      {ns && (
        <section aria-label="People with access">
          <h3 className="mb-2 text-sm font-semibold">People with access</h3>
          <ul className="divide-y divide-gray-200 rounded-lg border border-gray-200 dark:divide-gray-800 dark:border-gray-800">
            {members.isPending && (
              <li className="p-3 text-sm text-gray-500">Loading…</li>
            )}
            {members.data?.members.map((m) => (
              <li
                key={m.userId}
                aria-label={m.email}
                className="flex flex-wrap items-center gap-3 p-3 text-sm"
              >
                <span
                  aria-hidden="true"
                  className="grid size-8 shrink-0 place-items-center rounded-full bg-gray-100 text-xs font-semibold text-gray-600 uppercase dark:bg-gray-800 dark:text-gray-300"
                >
                  {(m.displayName || m.email).charAt(0)}
                </span>
                <span className="min-w-0 flex-1">
                  <span className="block truncate font-medium">
                    {m.displayName}
                    {m.userId === me && ' (you)'}
                  </span>
                  <span className="block truncate text-[13px] text-gray-500">
                    {m.email}
                  </span>
                </span>
                {owner && m.role !== 'owner' ? (
                  <>
                    <Select
                      aria-label={`Role for ${m.email}`}
                      className="h-9! w-auto! text-sm pointer-coarse:h-11!"
                      value={m.role}
                      disabled={change.isPending}
                      onChange={(e) =>
                        change.mutate({
                          userId: m.userId,
                          role: e.target.value,
                        })
                      }
                    >
                      <option value="viewer">Viewer</option>
                      <option value="editor">Editor</option>
                    </Select>
                    <Button
                      variant="ghost"
                      size="sm"
                      aria-label={`Remove ${m.email}`}
                      disabled={remove.isPending}
                      onClick={() => remove.mutate(m.userId)}
                    >
                      Remove
                    </Button>
                  </>
                ) : (
                  <span className="text-gray-500 capitalize">{m.role}</span>
                )}
              </li>
            ))}
          </ul>
        </section>
      )}

      <ErrorText>
        {(err && errorText(err)) || (members.error && errorText(members.error))}
      </ErrorText>
      {share?.encrypted &&
        (share.role === 'owner' || share.role === 'editor') && (
          <div className="mt-2 flex items-center gap-3 text-sm">
            <Button
              variant="outline"
              pending={rotate.isPending}
              onClick={() => rotate.mutate()}
            >
              Rotate key
            </Button>
            {rotate.isSuccess && (
              <span
                role="status"
                className="flex items-center gap-1.5 text-blue-700 dark:text-blue-300"
              >
                <SuccessTick />
                Key rotated: new files use a new key.
              </span>
            )}
          </div>
        )}
      <DialogFooter>
        {!owner && (
          <Button
            variant="destructive"
            pending={leave.isPending}
            onClick={() => leave.mutate()}
          >
            Leave share
          </Button>
        )}
        <Button variant="outline" onClick={onClose}>
          Done
        </Button>
      </DialogFooter>
    </Modal>
  )
}
