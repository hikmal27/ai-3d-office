'use client'

import { useState, type FormEvent } from 'react'
import { useOffice } from '@/lib/store'

/**
 * Kartu masuk, tampil saat backend membalas 401 (Go API, Phase 2). Mock API tidak pernah
 * membalas 401, jadi kartu ini tidak muncul selama pengembangan dengan mock.
 *
 * Kata sandi hanya dikirim ke `/api/v1/auth/login`; sesi disimpan Go di cookie httpOnly,
 * tidak pernah di localStorage atau state JavaScript.
 */
export default function LoginCard() {
  const login = useOffice((s) => s.login)
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  async function submit(e: FormEvent) {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setError(null)
    const err = await login(email.trim(), password)
    setBusy(false)
    if (err) {
      setError(err)
      setPassword('')
    }
  }

  return (
    <div className="vp-modal-backdrop vp-login-backdrop">
      <form className="vp-modal vp-login" onSubmit={submit} aria-labelledby="vp-login-title">
        <header className="vp-panel-head">
          <h2 id="vp-login-title">Masuk ke AI 3D Office</h2>
        </header>
        <div className="vp-pad flex flex-col gap-3">
          <label className="vp-sub" htmlFor="vp-login-email">EMAIL</label>
          <input
            id="vp-login-email"
            className="vp-input"
            type="email"
            autoComplete="username"
            autoFocus
            required
            value={email}
            onChange={(e) => setEmail(e.target.value)}
          />
          <label className="vp-sub" htmlFor="vp-login-password">KATA SANDI</label>
          <input
            id="vp-login-password"
            className="vp-input"
            type="password"
            autoComplete="current-password"
            required
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
          <button className="vp-btn" type="submit" disabled={busy || !email.trim() || !password}>
            {busy ? 'Memeriksa…' : 'Masuk'}
          </button>
          {error && (
            <div className="vp-note vp-note-bad" role="alert">
              {error}
            </div>
          )}
        </div>
      </form>
    </div>
  )
}
