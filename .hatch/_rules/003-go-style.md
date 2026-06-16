# 003 Go Style

Write Go in the spirit of Mat Ryer's coding patterns: optimize for
line-of-sight readability so the happy path is easy to scan and error handling
is explicit.

Prefer small focused functions, table-driven tests for cases, tiny interfaces
defined near their consumers, clear errors with useful context, and concrete
types until an abstraction has proved it is needed.

When in doubt, prefer to avoid needless abstraction, package-level cleverness,
and indirection that makes call flow harder to follow.
