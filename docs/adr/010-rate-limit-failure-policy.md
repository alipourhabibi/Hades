# ADR-010: What a rate limiter does when it cannot answer

## Status
Accepted (2026-08-15)

## Context

Every rate limiter in the server was written as some spelling of:

```go
allowed, err := s.cache.Allow(ctx, key, limit, window)
if err == nil && !allowed {
    return nil, connErr.ResourceExhausted("too many requests")
}
```

repeated inline at six call sites in `internal/hades/server/auth/`. The TOTP
limiter (`auth/totp.go:53-61`) went further and returned `nil` on two separate
paths: when the cache errored, and when no cache was wired at all.

The consequence is that login throttling, registration throttling,
password-reset throttling and TOTP attempt limiting all disappear together the
moment Redis is unreachable, and stay gone for as long as it is. A six-digit
TOTP code held by a caller with a password-authenticated session is guessable in
minutes with no limiter. The moment the limiter is unavailable is exactly the
moment an attacker wants it gone, and an attacker who can cause a cache outage,
or who simply waits for one, gets it.

Two further problems made the behaviour impossible to reason about:

- `Cache.Get` returned `(string, bool)` with no error, so a Redis outage was
  indistinguishable from a miss. At `auth/oauth.go:97` that surfaced as
  "invalid OAuth state" for every user; at `authorization/store.go:119` it
  became a silent fallback to the database on every request.
- `Allow` returned `(false, err)` on Redis failure (`cache/redis.go:66`) but
  always `(bool, nil)` on the in-memory backend (`cache/memory.go:162`).
  Switching `backends.cache` therefore changed the fail-open posture of every
  limiter in the system without any code changing.

## Decision

**Authentication endpoints fail closed. Read and bookkeeping paths fail open.
Both are expressed as named helpers, not as inline conditions.**

`internal/hades/server/auth/ratelimit.go` provides:

- `enforceLimit` refuses the request with `CodeUnavailable` when the limiter
  errors *and* when no cache is configured. Used by `Login`, `Register`,
  `RequestPasswordReset`, `ResendVerificationEmail`, `GetOAuthURL`,
  `PollDeviceToken`, `ApproveDeviceGrant` and the TOTP attempt check.
- `allowOnLimiterError` enforces the limit when the limiter answers and lets the
  request through when it cannot.

`Server.limitBearerAttempts` in the authorization interceptor uses the
fail-open shape deliberately and says why at the call site: it sits in front of
every authenticated request, so refusing on a cache outage takes the whole API
down rather than degrading one endpoint, and the secret it guards is a 256-bit
token rather than a password or a six-digit code. It bounds work, not guessing.

`Cache.Get` gains an error return and both backends report failure the same way,
so a caller that treats an outage as a miss is making a visible decision.

`Cache.Incr` is removed. It was on the interface, implemented twice, and never
called, and the in-memory implementation's counter map was the one structure the
janitor never swept.

## Alternatives rejected

**Fail open everywhere, as before.** Rejected: it makes the control decorative
on exactly the endpoints it exists for. A limiter that vanishes under adverse
conditions is a formality.

**Fail closed everywhere, including the interceptor.** Rejected: the bearer path
runs on every authenticated request. Coupling total API availability to cache
availability buys very little, because the thing being guessed is a 256-bit
token, and costs a full outage.

**Local in-process fallback limiter when the shared one is down.** Rejected for
now: with N replicas the effective limit becomes N times the configured one, and
a limit that silently multiplies under the exact conditions it matters is worse
than a stated refusal. Reopen this if refusal during cache outages turns out to
be a real availability problem in practice.

**Make the cache a hard startup dependency.** Partially adopted: the auth server
refuses at the endpoint rather than at boot, because the memory backend is a
valid single-node configuration and there is no deployment where the cache is
legitimately absent. `nil` now means misconfiguration, and is treated as one.

## Reopen this when

- Cache outages are observed to cause login outages in practice, and the
  frequency is high enough to trade some brute-force resistance for it.
- A per-replica fallback limiter with a correctly divided budget exists.
- An endpoint appears that is both credential-bearing and genuinely must stay
  available during a cache outage. It would need its own entry here.

## Cost

- A Redis outage now makes login, registration, password reset and TOTP
  verification return `Unavailable` instead of succeeding. This is intended and
  must be in the runbook.
- A deployment that fails to configure any cache cannot authenticate at all. It
  previously "worked", with no rate limiting whatsoever.
- `Cache.Get` returning three values touched every call site. That is a one-time
  cost for a permanent distinction between a miss and an outage.
