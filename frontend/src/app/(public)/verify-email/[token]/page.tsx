'use client';
import { useEffect, useState } from 'react';
import { useParams, useRouter } from 'next/navigation';
import { client } from '@/lib/rpc';
import { formatError } from '@/lib/connectError';
import { AuthenticationService } from '@/gen/api/auth/v1/auth_pb';

export default function VerifyEmailPage() {
  const { token } = useParams<{ token: string }>();
  const router = useRouter();
  const [status, setStatus] = useState<'loading' | 'success' | 'error'>('loading');
  const [message, setMessage] = useState('');

  useEffect(() => {
    if (!token) return;
    client(AuthenticationService).verifyEmail({ token })
      .then(() => {
        setStatus('success');
        setTimeout(() => router.push('/login'), 2500);
      })
      .catch((e: unknown) => {
        setStatus('error');
        setMessage(formatError(e));
      });
  }, [token]);

  return (
    <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'center', minHeight: '100vh', flexDirection: 'column', gap: 16 }}>
      {status === 'loading' && <p style={{ color: 'var(--c-fg-muted)' }}>Verifying your email…</p>}
      {status === 'success' && (
        <>
          <p style={{ color: 'var(--c-success)', fontWeight: 600, fontSize: 18 }}>Email verified!</p>
          <p style={{ color: 'var(--c-fg-muted)', fontSize: 14 }}>Redirecting to login…</p>
        </>
      )}
      {status === 'error' && (
        <>
          <p style={{ color: 'var(--c-danger)', fontWeight: 600, fontSize: 18 }}>Verification failed</p>
          <p style={{ color: 'var(--c-fg-muted)', fontSize: 14 }}>{message}</p>
        </>
      )}
    </div>
  );
}
