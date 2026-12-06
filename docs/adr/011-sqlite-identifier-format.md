# ADR-011: One identifier format in SQLite

## Status
Accepted (2026-08-15)

## Context

SQLite had two incompatible identifier formats in one database.

`migration/sqlite/001_schema.up.sql:9` gave `users.id` a hyphenated 36-character
default. Every other table, twenty of twenty-one, used
`lower(hex(randomblob(16)))`, which is 32 characters with no hyphens.
`uuid.UUID.String()` produces the hyphenated form.

The result was that every SQLite query addressing a row by id had to choose a
spelling, and a query that chose wrong matched nothing while reporting success:

- `RevokeSession` (`auth/session.go:74`) passed the raw request string to a
  `Revoke` that compared it unnormalised. The ownership check went through
  `GetByID`, which did normalise, so it passed; the `UPDATE` matched zero rows;
  `Exec` returned no error; the handler returned success and wrote an audit
  entry. A user revoking a session they believed compromised was told it
  worked. `Touch` and `MarkTOTPVerified` had the same gap.
- `commits.id` was written as `id.String()` into a column whose default was
  dashless, so the table held hyphenated ids while `modules.id` held dashless
  ones and `resources` held a mixture.
- `device_grants.api_token_id` bound a `*uuid.UUID` directly, whose
  `driver.Valuer` emits the hyphenated form, so the column could never join
  `api_tokens.id`.
- `DeleteByIds` deleted zero rows for hyphenated input.
- The workaround in the read paths, `REPLACE(id,'-','')` on the **column**,
  made the primary key index unusable and turned every resource-type resolution
  and every commit-by-id lookup into a full table scan of a table that grows
  with every module and every push.

Separately, the SQLite schema had drifted from PostgreSQL: no indexes or
uniqueness on `commits`, no index or `UNIQUE` on `api_tokens.token_hash` (a full
scan on every authenticated request, and duplicate hashes storable), no `UNIQUE`
on the device, verification and reset token hashes, no `ON DELETE` actions
anywhere, `org_memberships` with no `id` or `created_at`, and `modules`
defaulting `visibility` and `state` to 0 where PostgreSQL defaults both to 1.

## Decision

**Dashless is the storage format. Canonical hyphenated is the wire format.
Neither is inferred; both are converted at exactly one boundary.**

Three parts:

1. **Storage.** `migration/sqlite/004` migrates `users.id` to
   `lower(hex(randomblob(16)))`, normalises every column that references an id,
   and rebuilds the tables that needed the constraints, defaults and `ON DELETE`
   actions PostgreSQL has had since migration 003. Dashless was chosen because
   it was already the convention in twenty of twenty-one tables and is what
   the project convention documents.

2. **Inbound.** `sqlutil.ID` converts an identifier on the way into a query, and
   the SQLite implementations call it on every id parameter. It rewrites only a
   well-formed 36-character canonical UUID: stripping every hyphen from every
   string would corrupt any identifier that is not a UUID, and this function is
   called on the way into a `WHERE` clause where a wrong value is silent.
   Normalising the parameter in Go, never the column in SQL, is what keeps the
   index usable.

3. **Outbound.** `sqlutil.Canonical` converts on the way out, and every id
   scanned out of SQLite goes through it. Storage layout is an implementation
   detail; the identifier a caller receives is a contract. Without this the same
   API call returned different text depending on the configured backend, and a
   client comparing an id from one call against an id from another would see two
   spellings of the same value.

Where the interface could take a `uuid.UUID` instead of a `string`, it now does:
`session.Storage` takes `uuid.UUID` for every method that addresses a session,
which makes the class of bug that produced `RevokeSession` unrepresentable
rather than merely fixed.

`internal/hades/storage/db/parity_test.go` and `schema_parity_test.go` run the
same assertions against both backends and diff the two live schemas. They are
what stops this regrowing: every finding this ADR closes existed because the two
implementations were tested separately, mostly not at all, and never against
each other.

## Alternatives rejected

**Store canonical hyphenated ids in SQLite too, matching PostgreSQL exactly.**
It removes the outbound conversion entirely and is arguably the simpler end
state. Rejected because it means rewriting the defaults on twenty tables and
every existing row rather than one table, and because the project convention and
the existing helper both document dashless. If the outbound conversion ever
becomes a maintenance problem, this is the alternative to revisit.

**Keep `REPLACE(id,'-','')` in the predicates and change nothing else.** It is
what the code already did in three places, and it is correct in the sense of
matching. Rejected: it disables the index on the two hottest lookups in the
system, and it only ever got applied to the queries someone remembered, which is
precisely how `Revoke` came to report success without revoking.

**A custom SQLite scalar function to canonicalise ids in the projection.**
modernc.org/sqlite supports registering one. Rejected as magic: the conversion
would be invisible at the call site and would not exist for anyone reading the
SQL on its own.

## Reopen this when

- The outbound `Canonical` calls become a maintenance burden, or one is
  forgotten and ships. At that point storing canonical ids directly is the
  better trade.
- A third backend appears, which would make "the wire format is canonical UUID"
  worth enforcing at the interface rather than per implementation.

## Cost

- Every SQLite implementation now carries explicit conversion calls. They are
  mechanical and easy to omit; the parity suite is what catches an omission.
- Migration 004 rebuilds fifteen tables. It runs once, under the existing runner
  which disables foreign key enforcement and verifies with
  `PRAGMA foreign_key_check` before committing, but it is not a fast migration
  on a large database.
- Adding `UNIQUE` to columns that did not have it means the migration drops rows
  that are already duplicated. There should be none, but the migration says so
  explicitly rather than failing.
