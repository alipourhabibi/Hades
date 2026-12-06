# Architecture Decision Records

One file per decision. A record states the context that forced the decision, the
decision itself, the alternatives that were rejected and why, the conditions that
should make someone reopen it, and what it costs.

A record is written when a decision will outlive the change that prompted it.

Records are never edited to reflect a change of mind. A superseded record keeps
its text and gains a status line pointing at the record that replaced it.

Only the records that the code cites are kept here, so the numbers have gaps.

| # | Decision | Status |
|---|----------|--------|
| [007](007-concurrent-commit-handling.md) | Concurrent commit handling | Accepted |
| [010](010-rate-limit-failure-policy.md) | What a rate limiter does when it cannot answer | Accepted |
| [011](011-sqlite-identifier-format.md) | One identifier format in SQLite | Accepted |
