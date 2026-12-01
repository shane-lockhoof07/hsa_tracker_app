# 0002: HSA accounts with members, not per-person libraries

**Status:** accepted, 2026-11

## Context
An HSA is usually a family's: both partners pay for care and both need to add
receipts to the same pot. A per-person library with read-only sharing (the
model used in this project's sibling app) would make one partner a guest in
the other's records.

## Decision
Receipts belong to an **account**. Members have a role per account: owner
(members and everything else), contributor (upload, edit, mark used, delete),
viewer (read). Global roles are only admin and member; admins manage people
and settings but get no access to accounts they don't belong to.

## Consequences
- A household shares one account; a separate HSA is a separate account.
- Access checks are always "is this person a member of this receipt's account,
  with at least this role", which is what the generated access matrix tests.
- An account can't lose its last owner.
