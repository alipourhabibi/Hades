'use client';

import type { DescService } from '@bufbuild/protobuf';
import { Code, ConnectError, createClient, type Client, type Interceptor } from '@connectrpc/connect';
import { createConnectTransport } from '@connectrpc/connect-web';

import { clearToken, clearUsername, isSignedIn } from './auth';

// signOutOnUnauthenticated ends a session the server no longer accepts.
// It runs only when the browser thinks it is signed in, so a signed-out page
// that calls a protected method gets the error and no redirect.
const signOutOnUnauthenticated: Interceptor = (next) => async (req) => {
  try {
    return await next(req);
  } catch (err) {
    if (err instanceof ConnectError && err.code === Code.Unauthenticated && isSignedIn()) {
      await clearToken();
      clearUsername();
      window.location.href = '/login';
    }
    throw err;
  }
};

// The transport posts Connect JSON to the Next proxy route. The proxy adds the
// session token from the HttpOnly cookie, so nothing here reads the token.
const transport = createConnectTransport({
  baseUrl: '/api/rpc',
  interceptors: [signOutOnUnauthenticated],
  fetch: (input, init) =>
    fetch(input, { ...init, credentials: 'same-origin' }).catch((err: unknown) => {
      if (err instanceof Error && err.name === 'AbortError') throw err;
      throw new ConnectError('Backend unreachable. Is the server running?', Code.Unavailable);
    }),
});

// client returns a typed client for one generated service.
export function client<S extends DescService>(service: S): Client<S> {
  return createClient(service, transport);
}
