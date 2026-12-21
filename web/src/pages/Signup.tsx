import { Code } from '@connectrpc/connect'
import { useMutation } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { Link } from 'react-router'
import {
  auth,
  createPasskey,
  deviceInfo,
  errorText,
  passkeysSupported,
  signedIn,
} from '../api'
import { Button } from '../components/button'
import { AuthCard, ErrorText, Field, link } from '../ui'

export default function Signup() {
  const [usePassword, setUsePassword] = useState(!passkeysSupported)
  const [email, setEmail] = useState('')
  const [displayName, setDisplayName] = useState('')
  const [password, setPassword] = useState('')

  const m = useMutation({
    mutationFn: async () => {
      const device = deviceInfo()
      if (usePassword) {
        const r = await auth.register({ email, password, displayName, device })
        return signedIn(r.session, true)
      }
      const begin = await auth.beginPasskeyRegistration({ email, displayName })
      const credentialJson = await createPasskey(begin.optionsJson)
      const r = await auth.finishPasskeyRegistration({
        challengeId: begin.challengeId,
        credentialJson,
        passkeyName: device.name,
        device,
      })
      signedIn(r.session)
    },
  })
  const error =
    m.error &&
    errorText(m.error, {
      [Code.AlreadyExists]: 'An account with this email already exists.',
    })

  function submit(e: FormEvent) {
    e.preventDefault()
    m.mutate()
  }

  return (
    <AuthCard title="Create your account">
      <form onSubmit={submit} className="flex flex-col gap-3">
        <Field
          label="Email"
          type="email"
          autoComplete="email"
          required
          value={email}
          onChange={(e) => setEmail(e.target.value)}
        />
        <Field
          label="Display name"
          autoComplete="name"
          required
          value={displayName}
          onChange={(e) => setDisplayName(e.target.value)}
        />
        {usePassword && (
          <Field
            label="Password"
            type="password"
            autoComplete="new-password"
            required
            minLength={8}
            hint="At least 8 characters."
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
        )}
        <ErrorText>{error}</ErrorText>
        <Button type="submit" disabled={m.isPending}>
          {m.isPending
            ? 'Creating account…'
            : usePassword
              ? 'Create account'
              : 'Create account with a passkey'}
        </Button>
      </form>
      {!usePassword && (
        <button
          type="button"
          className={`${link} self-start`}
          onClick={() => {
            m.reset()
            setUsePassword(true)
          }}
        >
          Use a password instead
        </button>
      )}
      <p className="text-sm">
        Already have an account?{' '}
        <Link to="/login" className={link}>
          Sign in
        </Link>
      </p>
    </AuthCard>
  )
}
