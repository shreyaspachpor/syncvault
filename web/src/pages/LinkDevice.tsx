import { useMutation } from '@tanstack/react-query'
import { useRef } from 'react'
import { useSearchParams } from 'react-router'
import { devices, errorText } from '../api'
import { Button } from '../components/button'
import { AuthCard, ErrorText } from '../ui'

const platforms: Record<string, string> = {
  windows: 'Windows',
  macos: 'macOS',
  linux: 'Linux',
}

type Request = {
  port: string
  state: string
  name: string
  platform: string
  version: string
}

/** Checks the desktop app's link request; returns null if anything is off. */
function parseRequest(q: URLSearchParams): Request | null {
  const port = q.get('port') ?? ''
  const state = q.get('state') ?? ''
  const name = (q.get('name') ?? '').trim()
  const platform = q.get('platform') ?? ''
  const version = (q.get('version') ?? 'dev').slice(0, 50)
  const n = Number(port)
  if (!/^\d{4,5}$/.test(port) || n < 1024 || n > 65535) return null
  if (!/^[\w-]{16,128}$/.test(state)) return null
  if (!name || name.length > 100 || !(platform in platforms)) return null
  return { port, state, name, platform, version }
}

/**
 * The desktop app opens this page (behind sign-in) to link itself: on confirm we register it as a
 * device and post its tokens to the app's one-shot listener. Only ever to 127.0.0.1 — the port is
 * the only part of the target taken from the URL.
 */
export default function LinkDevice() {
  const [params] = useSearchParams()
  const req = parseRequest(params)
  const form = useRef<HTMLFormElement>(null)
  const link = useMutation({
    mutationFn: async (r: Request) => {
      const res = await devices.registerDevice({
        device: {
          name: r.name,
          platform: r.platform,
          clientVersion: r.version,
        },
      })
      const s = res.session
      if (!s?.refreshToken)
        throw new Error('The server did not return a device session.')
      return s
    },
    onSuccess: (s) => {
      const f = form.current!
      const set = (k: string, v: string) => {
        ;(f.elements.namedItem(k) as HTMLInputElement).value = v
      }
      set('device_id', s.deviceId)
      set('access_token', s.accessToken)
      set('refresh_token', s.refreshToken)
      set('user_id', s.userId)
      f.submit()
    },
  })

  if (!req) {
    return (
      <AuthCard title="Invalid link request">
        <p className="text-sm leading-relaxed">
          This link didn’t come from the SyncVault desktop app, or it is
          incomplete. Run <code>syncvault login</code> again.
        </p>
      </AuthCard>
    )
  }
  return (
    <AuthCard title="Link this computer?">
      <p className="text-sm leading-relaxed">
        <strong>{req.name}</strong> ({platforms[req.platform]}) is asking to
        sync your files. Only continue if you just ran{' '}
        <code>syncvault login</code> on it.
      </p>
      <ErrorText>{link.error && errorText(link.error)}</ErrorText>
      <div className="flex gap-2">
        <Button
          type="button"
          size="lg"
          className="flex-1"
          pending={link.isPending || link.isSuccess}
          onClick={() => link.mutate(req)}
        >
          Link computer
        </Button>
        <Button
          type="button"
          variant="line"
          size="lg"
          className="flex-1"
          onClick={() => window.close()}
        >
          Cancel
        </Button>
      </div>
      <form
        ref={form}
        hidden
        method="post"
        action={`http://127.0.0.1:${req.port}/callback`}
      >
        <input type="hidden" name="state" value={req.state} readOnly />
        <input type="hidden" name="device_id" />
        <input type="hidden" name="access_token" />
        <input type="hidden" name="refresh_token" />
        <input type="hidden" name="user_id" />
      </form>
    </AuthCard>
  )
}
