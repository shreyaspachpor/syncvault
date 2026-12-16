import { useMutation, useQuery } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { useNavigate } from 'react-router'
import { errorText, queryClient, reasonOf, shares, useSession } from '../api'
import { ErrorReason } from '../gen/syncvault/v1/errors_pb'
import { grantAccess, removeVaultMember, rotateVault } from '../crypto/keys'
import type { FileInfo } from '../gen/syncvault/v1/files_pb'
import type { SharedFolder } from '../gen/syncvault/v1/share_pb'
import {
  danger,
  ErrorText,
  Field,
  input,
  link,
  Modal,
  primary,
  secondary,
} from '../ui'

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
        <p className="mb-3 text-sm">
          🔒 This is an encrypted vault. Invitees must have set up encryption
          (Settings) first; the vault key is sealed to them here, in your
          browser. Removing someone also rotates the vault key, so they cannot
          read files added afterwards. Files they could already open stay
          readable to them: that cannot be taken back.
        </p>
      )}
      {owner && (
        <form onSubmit={submit} className="mb-4 flex flex-col gap-3">
          <Field
            label="Email"
            type="email"
            required
            autoFocus
            value={email}
            onChange={(e) => setEmail(e.target.value)}
          />
          <div className="flex items-end gap-2">
            <label className="flex flex-1 flex-col gap-1 text-sm font-medium">
              Role
              <select
                className={input}
                value={role}
                onChange={(e) => setRole(e.target.value)}
              >
                <option value="viewer">Viewer (can view and download)</option>
                <option value="editor">Editor (can change files)</option>
              </select>
            </label>
            <button
              type="submit"
              className={primary}
              disabled={invite.isPending}
            >
              Invite
            </button>
          </div>
        </form>
      )}

      {ns && (
        <section aria-label="People with access">
          <h3 className="mb-2 text-sm font-semibold">People with access</h3>
          <ul className="mb-3 divide-y divide-gray-200 rounded-md border border-gray-200 dark:divide-gray-800 dark:border-gray-800">
            {members.data?.members.map((m) => (
              <li
                key={m.userId}
                aria-label={m.email}
                className="flex flex-wrap items-center gap-2 p-2 text-sm"
              >
                <span className="min-w-0 flex-1">
                  <span className="block truncate font-medium">
                    {m.displayName}
                    {m.userId === me && ' (you)'}
                  </span>
                  <span className="block truncate text-gray-500">
                    {m.email}
                  </span>
                </span>
                {owner && m.role !== 'owner' ? (
                  <>
                    <select
                      aria-label={`Role for ${m.email}`}
                      className="rounded-md border border-gray-300 bg-white px-2 py-1 text-sm dark:border-gray-700 dark:bg-gray-900"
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
                    </select>
                    <button
                      className={link}
                      aria-label={`Remove ${m.email}`}
                      disabled={remove.isPending}
                      onClick={() => remove.mutate(m.userId)}
                    >
                      Remove
                    </button>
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
          <div className="mb-3 text-sm">
            <button
              className={secondary}
              disabled={rotate.isPending}
              onClick={() => rotate.mutate()}
            >
              Rotate key
            </button>
            {rotate.isSuccess && (
              <span
                role="status"
                className="ml-2 text-green-700 dark:text-green-400"
              >
                Key rotated: new files use a new key.
              </span>
            )}
          </div>
        )}
      <div className="flex justify-end gap-2">
        {!owner && (
          <button
            className={danger}
            disabled={leave.isPending}
            onClick={() => leave.mutate()}
          >
            Leave share
          </button>
        )}
        <button className={secondary} onClick={onClose}>
          Done
        </button>
      </div>
    </Modal>
  )
}
