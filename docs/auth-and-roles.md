# Auth and access

## Two kinds of role

**Global role** (what you can do to the app):

| | Use the app | Manage people, AI settings, the overnight schedule, read the audit log |
|---|---|---|
| member | yes | no |
| admin | yes | yes |

**Account role** (what you can do in one HSA account):

| | Read receipts | Upload, edit, mark used, delete | Manage members, rename |
|---|---|---|---|
| viewer | yes | no | no |
| contributor | yes | yes | no |
| owner | yes | yes | yes |

An account always keeps at least one owner. Being an admin does **not** let you
read an account you aren't a member of.

## Sessions

`POST /api/auth/login` checks the password (argon2id) and sets a session
cookie: HttpOnly, Secure, SameSite=Lax. The cookie carries a random token; the
`sessions` table holds only its SHA-256.

A session ends after 14 days unused or 30 days in total, or on sign-out, "sign
out everywhere", a password change (every *other* session), an admin reset, or
deactivation.

## Rate limits

| Limit | Default |
|---|---|
| Failed sign-ins per username | 5 per 15 minutes |
| Sign-in attempts per address | 20 per 15 minutes |

The address is the one seen `FORWARDED_HOPS` proxies back (each proxy appends
one `X-Forwarded-For` entry); a client can prepend entries but not change the
ones the proxies added.

## CSRF

Every non-GET request must carry `X-Requested-With: hsa`. Browsers won't let a
cross-site page add that header without a CORS preflight, and the API answers
none. SameSite=Lax is the second layer.

## How access is decided

`api-go/internal/api/api.go`: `Routes()` lists every endpoint with a policy:

| Policy | Who |
|---|---|
| public | anyone |
| user | anyone signed in |
| admin | global admins |
| account-read / -write / -owner | members of `{aid}` with at least that role |
| receipt-read / -write | members of the receipt's account, likewise |

One wrapper (`guard`) enforces it: signed out → 401; not a member → **404**
(the account or receipt doesn't exist as far as you can tell); a member
without the role → 403; otherwise the handler runs.

## The access matrix test

`internal/api/matrix_test.go` reads `Routes()` and calls every route as six
people: signed out, an outsider, a viewer, a contributor, an owner, and an
admin who isn't a member, each in a fresh database, and checks every answer
against the policy. Another test sends every state-changing route without the
CSRF header. Removing the membership check makes the matrix fail.

## First admin

```bash
hsa-api create-admin --username alice --display-name "Alice"
```

It prompts for the password (or reads `HSA_ADMIN_PASSWORD`). On a database
migrated from the old single-user version, it claims the existing receipts.

## Demo mode

With `HSA_DEMO=true`, three accounts with published passwords exist. Anything
that would let a visitor lock others out or reach outside is refused (password
and member changes, people, AI settings, the schedule); every address has a
request budget; everything resets nightly.
