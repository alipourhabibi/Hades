# ADR-007: Concurrent Commit Handling

## Status
Accepted (2026-08-11)

## Context

The push path is a read-modify-write with no concurrency control at any layer.
In `internal/hades/server/content/upload.go`:

- `:172` reads the module's latest commit.
- `:189` reads that commit's blobs out of git.
- `:239` digests the merge of those blobs with the incoming files.
- `:247` checks whether a commit with that digest already exists.
- `:310` writes the new commit, whose parent is whatever the branch pointed at
  when `PutFiles` opened the repository.

`gogit/operation.go:86` then moves the branch with an unconditional
`SetReference`, and the Gitaly backend passes `Force: true`
(`gitaly/operation.go:63`).

Two pushes to one module that overlap lose data. The second computes its tree
from the first push's parent, so files the first added are missing from the
second's tree, and the second's ref update discards the first commit. Both calls
return success. The database has a valid row for each, so nothing detects it.

`RollbackCommit` (`gogit/operation.go:146`) compounds it: it resets the branch to
the caller's remembered `previousHead` with no check that the branch still points
where the caller thinks, so a failed database transaction on one push can revert
a different push that succeeded.

There is a third, narrower race at `:247`: the digest dedup is a check-then-act
against the unique index added in migration 027.

## Decision

**Compare-and-swap on the branch reference is the authority. A module-scoped
advisory lock sits above it so the common case waits instead of failing.**

Both, not either.

- **CAS** makes the lost update impossible. `PutFiles` takes an
  `expectedOldOID`; go-git uses `storer.CheckAndSetReference(new, old)`, Gitaly
  uses the `expected_old_oid` field `UserCommitFiles` already accepts, and
  `Force: true` is removed. `RollbackCommit` becomes a CAS too: undo only if the
  branch still points at the commit being undone, otherwise log and leave it.
- **The lock** exists because CAS alone converts every race into a user-visible
  `buf push` failure, and two engineers pushing to a busy module within the same
  second is normal, not exceptional. The lock is held across the read, the
  digest, and the git write, so the second pusher waits a moment and then
  succeeds against the first pusher's tree.

The lock is advisory and is never trusted for correctness. It can be lost to a
process restart, a TTL expiry, or a Redis failover, and in every one of those
cases CAS is what still holds. This is why both are needed and why the lock may
be implemented as cheaply as a `sync.Map` of mutexes on a single node.

Implementations: single node, a mutex map keyed by module ID in the handler.
Multi node, `SET NX PX` over the existing `cache.Cache`, which both backends
already provide. Bounded acquisition wait (5 s), TTL longer than the upload
deadline (30 s, matching `uow.Do`).

**A CAS failure is `FAILED_PRECONDITION`**, with the module named, not
`Internal`. Whether to retry is the client's decision, and the code is what tells
it the push is retryable.

**Two identical concurrent pushes both succeed.** When the commit insert hits the
`(module_id, digest_value)` unique index, return the existing commit rather than
the driver error, which makes a concurrent duplicate behave exactly like the
sequential re-push that already returns the existing commit.

## Why not the alternatives

**Database row lock on `modules` for the duration of the push.** Holds a
PostgreSQL transaction open across git I/O and, when linting is enabled, across
a `buf lint` subprocess. An earlier fix already removed that pattern from this
path; reintroducing it trades a data-loss bug for a connection-exhaustion bug.

**Advisory lock only, no CAS.** Correct only while the lock is. Every failure
mode of the lock becomes silent data loss in git, which is the worst possible
place to put it.

**CAS only, no lock.** Correct, and it makes normal concurrent use of a shared
module fail visibly and often. Users would learn to retry by hand; that is a bad
product.

**Serialise all pushes globally.** Simple and correct. Also makes one slow lint
on one module block every other module in the registry.

**Server-side merge on conflict.** Retry the read-modify-write against the new
head when CAS fails. Attractive, and deferred: it is a policy decision about what
should happen when two pushes touch the same file, and the retry loop is
straightforward to add later on top of CAS. Not in this change.

## Revisit When

- Lock contention shows up in telemetry as meaningful wait time, which would mean
  the lock is being held across work that could move outside it (the lint
  subprocess is the first candidate).
- Users ask for automatic merge on conflict rather than a retryable error.

## Consequences

- The `PutFiles` signature changes for both git backends, and the Gitaly
  implementation loses `Force: true`, which is the change most likely to surface
  latent assumptions elsewhere.
- A rollback that CAS refuses leaves an unreferenced commit object in the
  repository. That is garbage collectable, not corruption, and is strictly better
  than reverting somebody else's successful push.
- `buf push` can now fail with `FAILED_PRECONDITION` where it previously appeared
  to succeed. That is the point: it was not succeeding.
- The concurrency test that proves this (N concurrent uploads of disjoint file
  sets, every acknowledged file present in the final tree) must be written first
  and must fail against the current code. A test that passes before the fix is
  testing nothing.

## Related

- An earlier change on this same path, which set the order of the git write
  and the database transaction.
- ADR-005, the file digest cache: the digest dedup this ADR makes race-safe.
- ADR-009, the scale plan: the multi-node deployment shape that makes the
  distributed lock necessary rather than optional.
