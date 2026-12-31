# Threat model

## What's worth protecting

| Asset | Why it matters |
|---|---|
| Receipt images and their line items | Medical detail: prescriptions, providers, dates, amounts. |
| Who claimed what, and when | Financial records with tax consequences. |
| API keys saved in the app | They cost money. |
| AI spend | A stolen session or a loop could run up a bill. |
| The network the app runs on | The app makes outbound calls; it must not become a way into the LAN. |

## Who we defend against

1. **Someone on the internet**, once the app is exposed: password guessing,
   session theft, CSRF, probing for other people's receipts.
2. **A signed-in person going beyond their role**: a viewer editing, a member of
   one HSA account reading another, anyone fetching a receipt image by id.
3. **A malicious or mistaken setting**: a provider URL pointing at the LAN or a
   cloud metadata service (SSRF).
4. **Hostile files**: a decompression bomb, a script disguised as an image, a
   PDF that runs code when opened.
5. **Leaks through logs, errors, backups or the repo.**

Out of scope: root on the host; someone with both the master key and a copy of
the database. Model output is untrusted data: it is validated (amounts, dates,
statuses) and never executed.

## Controls

### Getting in
- argon2id passwords (at least 10 characters); a missing user costs the same
  time to check as a wrong password.
- Server-side sessions: a random token in an HttpOnly, Secure, SameSite=Lax
  cookie; the database stores only its SHA-256. 14 days idle, 30 days total;
  ended by sign-out, "sign out everywhere", a password change (other
  sessions), a reset, or deactivation.
- Login limits: 5 failures per username and 20 attempts per address per 15
  minutes. The client address is counted from the trusted proxies
  (`FORWARDED_HOPS`), so a spoofed `X-Forwarded-For` doesn't help.
- Every state-changing request must send `X-Requested-With: hsa`; a cross-site
  page can't, and the API grants no CORS.

### Staying in your lane
- Every route is declared in one table with an access policy, enforced by one
  wrapper. Handlers never decide who may call them.
- An account or receipt you don't belong to answers **404**, so ids can't be
  probed; belonging without the role answers **403**.
- Receipt images, and the small copies the app shows, are served only through that check, with
  `Content-Security-Policy: sandbox` and `nosniff`: a hostile PDF or image
  can't run script as the user.
- **A test generated from the route table** calls every route as a signed-out
  visitor, an outsider, a viewer, a contributor, an owner, and an admin who
  isn't a member, and checks each answer against the policy.

### Files
- Types come from the bytes (JPEG, PNG, WebP, HEIC, PDF), never the file name,
  and files are stored under the detected type.
- Size limits at nginx (21 MB) and the API (20 MB); the worker refuses images
  over 50 megapixels before decoding them.
- Stored paths are relative and every access goes through one function that
  refuses anything leaving the receipt root.

### Outbound requests (SSRF)
- Provider URLs typed into the app must be `https`, without credentials, query
  or fragment, and resolve to a **public** address, unless the host is in
  `OUTBOUND_ALLOW_HOSTS`, which only the deployment can set. Checked when saved
  and again before every call.
- Underneath, NetworkPolicies: the API can reach only the worker; the worker
  only public addresses on 443 and model-hub's pods on 8080 (the home GPU
  queue, which takes only requests that carry its app token); nothing else in
  the cluster or the LAN is reachable unless an overlay adds it.

### Secrets
- Keys saved in the app are sealed with AES-256-GCM under a master key held
  only in the cluster Secret, bound to their row (associated data) and
  versioned for rotation. The UI only ever shows the last four characters.
- The worker holds no keys: the API sends one per call, inside the cluster.
- Errors from providers are reduced to short categories; a 500 never echoes
  internal detail. Line-item logging (medical detail) is off by default.
- CI runs gitleaks and a direct check for Anthropic-style keys over the full
  history (gitleaks alone has missed that format).

### Cost
- Every model call is recorded with tokens and estimated cost. A model with no
  known price is charged at the highest known rate.
- Monthly limit per person (default $5), checked before each call. Overnight
  work over the limit waits a day instead of failing.

### The box
- Non-root containers with read-only root filesystems, no capabilities and the
  RuntimeDefault seccomp profile; Pod Security `restricted` is enforced.
- Base images pinned by digest; Python dependencies installed from a
  hash-locked file; Go modules verified.
- The audit log is append-only by database trigger: sign-ins, people, members,
  AI settings, deletions.

### Backups
- A consistent database snapshot every night, synced with the receipts to an
  encrypted remote: nothing readable leaves the house. The sync refuses to run
  when the volume has no receipts, or lacks more than a few that the backup has
  (a lost disk would otherwise empty the backup), and keeps deleted and replaced
  files for 30 days from the day they went.

## Known gaps

- No second factor yet; single sign-on via OIDC is planned (`users.oidc_sub`
  is reserved for it).
- Rate limits and the job worker are in-process: right for one replica (the
  design), reset on restart.
- The model decides eligibility; a person is expected to review. The review
  flags and the overnight check reduce, not remove, the need.
