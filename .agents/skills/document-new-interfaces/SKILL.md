---
name: document-new-interfaces
description: Keep repository README reference documentation synchronized with newly created commands, functions, API endpoints, and other callable interfaces. Use whenever implementation work adds or materially changes one of these interfaces; do not invoke for documentation-only work or internal refactors that add no callable interface.
---

# Document New Interfaces

Treat README documentation as part of implementing a new interface, not as optional follow-up work.

## Required workflow

1. Before editing, find the repository's primary `README.md` and inspect its existing command/API reference structure. Preserve that organization and tone.
2. When adding or materially changing a command, function, HTTP endpoint, configuration entry point, or other callable interface, update the README in the same change.
3. Give each new interface a concise entry containing:
   - Its exact name or invocation syntax.
   - What it does and when to use it.
   - Required arguments, inputs, or prerequisites.
   - Output, return value, exit behavior, or observable side effects when relevant.
   - One minimal, copyable example for user-operated commands or endpoints.
4. For functions, document the public or reusable contract at the level appropriate to the repository. Group related functions in a compact table or subsection instead of producing a symbol dump. Private helpers need an entry only when the repository README already catalogs internal functions or the helper is operationally significant.
5. If a command or function is renamed or removed, update or remove its existing README entry so stale instructions do not remain.
6. Verify names, flags, paths, examples, defaults, and exit semantics against the implementation or tests. Never document planned behavior as already available.

## Completion rule

Do not report implementation work complete while a new or changed interface lacks a corresponding README update. In the final response, mention the README reference that was added or updated.

If no primary README exists, create a concise root `README.md` reference section unless the user has specified another canonical documentation location.
