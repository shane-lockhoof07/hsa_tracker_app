# CLAUDE.md

A self-hosted place for a household's Health Savings Account receipts: a vision model itemises
each one and judges what is eligible, a stronger model checks it overnight, and the app picks
receipts that add up to a reimbursement. Runs on a Raspberry Pi; the repo is public and the data
is medical. Read `docs/adr/` before changing how parts fit together, `docs/auth-and-roles.md`
and `docs/threat-model.md` before touching access or files, and `docs/ai-routing.md` before
touching anything that calls a model.

## Layout

- `api-go/`: Go, standard library HTTP, SQLite. Owns all state: database, files, keys, jobs,
  spending. In `internal/`:
  - `api/` (handlers; `Routes()` in `api.go` lists every endpoint with its policy), `store/`,
    `db/` (`migrations/NNNN_name.sql`, embedded, applied at start).
  - `refine/` (the overnight pass), `jobs/`, `deduct/` (choosing receipts), `money/`, `files/`,
    `ai/` (settings, prices), `ocr/` (calls the worker), `demo/`.
- `service-ocr/`: Python, FastAPI. The stateless worker: `worker/receipt.py` (prompt and schema),
  one file per provider, `qualification.py` (eligible amount and tax share).
- `frontend/`: Vue 3 + Vuetify, built with Vite, served by nginx with a strict CSP
  (`security-headers.conf`). `src/views/`, `src/components/`, `src/services/api.js`.
- `deploy/`: Kubernetes manifests (kustomize).

## Rules that are easy to break

- **A person has the last word.** The overnight pass never changes a receipt someone confirmed,
  edited or marked used: it attaches a suggestion. Every reading is kept.
- **Money is integer cents** (`money.Cents`) wherever Go stores, sums or compares it. Floats
  appear only at the edges: JSON to the frontend and from the worker.
- **A partly eligible receipt stores only its eligible amount,** with sales tax shared out by
  the eligible part. A reimbursement never goes over the amount asked for, and uses whole
  receipts.
- **Every route declares a policy in `Routes()`,** and the wrapper (`guard`) enforces it:
  handlers don't decide who may call them. `matrix_test.go` calls every route as every kind of
  person. Someone who isn't a member gets a 404, not a 403, and that includes admins.
- **A new route that changes accounts or settings, or reaches outside,** usually also belongs in
  `demoBlocked` in `api.go`, or a demo visitor can use it.
- **The worker stores nothing and holds no keys.** It gets the file, model and key with each
  call. Keep state in the API.
- **Receipts are medical records.** Never log vendors, items, amounts, file contents or keys
  (the worker's `LOG_CLASSIFICATION` stays off by default).
  Keys are encrypted in the database and never returned beyond the last four characters.
- **Changing what the model is asked** (`worker/receipt.py`) means changing `PROMPT_VERSION`.
  Eligibility follows IRS Publication 502: don't change a rule from memory, say in the PR what
  it is based on. The tests can't show that a prompt classifies well, and
  `check_classification.py` makes paid calls: leave it to the reviewer.
- **One API process, by design** (ADR 0001): rate limits and the job worker live in memory.
- **Migrations must let the previous release run.** A failed update goes back one version on the
  new database (`.github/older-version.sh`): add columns and tables, never rename or drop one
  the last release uses. Number them without gaps.
- **No third-party scripts, fonts or calls from the browser** (CSP).
- **The app is used on phones.** Check that a page still works at 360px wide.
- **Server checks must accept everything the app itself produces.** Errors say what was wrong.
- No new dependencies unless the task needs one; Python dependencies are hash-locked
  (`requirements.lock`), so say why in the PR.

## Checks (the same as CI)

- `api-go/`: `go mod verify`, `go vet ./...`, `go test ./...`. No database server needed.
  `internal/refine`, `internal/store` and `internal/jobs` have no tests of their own; the ones in
  `internal/api` cover them.
- `service-ocr/`: Python 3.12 on Linux. `pip install --require-hashes -r requirements.lock`,
  `pip install pytest pytest-asyncio`, `pytest -q`. No keys or network needed.
- `frontend/`: `npm ci`, `npm run build`. There are no frontend tests: say what you checked by
  hand and what you could not (how it looks on a phone). A PR that changes `frontend/`
  gets before/after screenshots of the demo in a comment (`.github/screenshots/`); a new view
  needs adding to `pages.json` there.

## Style

- Comments say why, in plain sentences. Small, focused changes: don't reformat or rename code
  the task doesn't touch. Several Go files aren't gofmt-clean: format the lines you change, not
  the whole file.
- Never put real vendors, amounts, dates, people or receipt images in code, tests or the PR:
  make them up, as `internal/demo` does. Tests reuse the fake keys already there.
- PR descriptions: what changed, why, how it was tested, and anything you guessed.
