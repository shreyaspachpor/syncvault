import { Code } from '@connectrpc/connect'
import { useMutation } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { Link } from 'react-router'
import {
  auth,
  deviceInfo,
  errorText,
  getPasskey,
  passkeysSupported,
  signedIn,
} from '../api'
import { Button } from '../components/button'
import { AuthCard, ErrorText, Field, link } from '../ui'

const loginErrors = {
  [Code.Unauthenticated]: 'Invalid email or password.',
  [Code.ResourceExhausted]: 'Too many attempts, try again in a minute.',
}

export default function Login() {
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')

  const passkey = useMutation({
    mutationFn: async () => {
      const begin = await auth.beginPasskeyLogin({ email: '' })
      const credentialJson = await getPasskey(begin.optionsJson)
      const r = await auth.finishPasskeyLogin({
        challengeId: begin.challengeId,
        credentialJson,
        device: deviceInfo(),
      })
      signedIn(r.session)
    },
  })
  const pw = useMutation({
    mutationFn: async () => {
      const r = await auth.login({ email, password, device: deviceInfo() })
      signedIn(r.session, true)
    },
  })
  const busy = passkey.isPending || pw.isPending
  const error = passkey.error
    ? errorText(passkey.error, {
        [Code.Unauthenticated]: 'That passkey was not recognised.',
      })
    : pw.error && errorText(pw.error, loginErrors)

  function submit(e: FormEvent) {
    e.preventDefault()
    passkey.reset()
    pw.mutate()
  }

  return (
    <AuthCard title="Sign in">
      {passkeysSupported && (
        <>
          <Button
            type="button"

            disabled={busy}
            onClick={() => {
              pw.reset()
              passkey.mutate()
            }}
          >
            {passkey.isPending
              ? 'Waiting for passkey…'
              : 'Sign in with a passkey'}
          </Button>
          <p className="text-center text-xs text-gray-500">
            or use your password
          </p>
        </>
      )}
      <form onSubmit={submit} className="flex flex-col gap-3">
        <Field
          label="Email"
          type="email"
          autoComplete="username"
          required
          value={email}
          onChange={(e) => setEmail(e.target.value)}
        />
        <Field
          label="Password"
          type="password"
          autoComplete="current-password"
          required
          value={password}
          onChange={(e) => setPassword(e.target.value)}
        />
        <ErrorText>{error}</ErrorText>
        <Button
          type="submit"
          variant={passkeysSupported ? 'outline' : 'default'}
          disabled={busy}
        >
          {pw.isPending ? 'Signing in…' : 'Sign in'}
        </Button>
      </form>
      <p className="text-sm">
        New here?{' '}
        <Link to="/signup" className={link}>
          Create an account
        </Link>
      </p>
    </AuthCard>
  )
}
