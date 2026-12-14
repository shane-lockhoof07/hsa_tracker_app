# HSA receipt tracker

A self-hosted place to keep Health Savings Account receipts, and to know which
ones you can still reimburse yourself for.

Upload a photo or PDF of a receipt. A fast vision model reads it straight away,
itemises it and decides what is HSA-eligible under IRS Publication 502. Overnight,
a stronger model reads it again and checks the first reading. When you want money
out of the HSA, the app picks unused eligible receipts that add up to the amount
and marks them used.

Built to run on a Raspberry Pi 5 under k3s, for a household that shares one HSA.

![Receipts](docs/images/receipts.png)

## What it does

- **Receipts, itemised.** Vendor, date, the eligible amount (only the qualifying
  lines on a mixed receipt, with tax apportioned), and every line with the model's
  reason. Photos, HEIC and multi-page PDFs (an EOB's total is often on page 2).
- **Fast now, better overnight.** The overnight pass never silently overwrites
  something a person has checked: it attaches a suggestion to accept or dismiss.
  A receipt nobody has touched takes the better reading, flagged for a look.
- **Review with the evidence.** The image beside every reading, item by item.
  Confirmations and corrections are saved as labelled training data
  (`hsa-api export-labels`), the raw material for evaluating or fine-tuning a
  local model.
- **Reimburse yourself.** Give an amount; it finds the unused eligible receipts
  that come closest without going over, oldest first.
- **A shared, private account.** HSA accounts with owners, contributors and
  viewers; a household shares one, nobody else can see it.
- **Any model, set in the UI.** Anthropic, local models on the home GPU through
  model-hub's queue, anything OpenAI-compatible (including a local Ollama), or
  plain Tesseract OCR. Per tier: model, effort and refusal
  fallback. Monthly spend limits per person.
- **Backups that include everything.** Receipts and a nightly database snapshot,
  synced to an encrypted remote (rclone crypt) with 30 days of versions.

![Reviewing a receipt](docs/images/review.png)

## Architecture

```mermaid
flowchart LR
    browser[Browser] --> ingress[Ingress] --> web[nginx + Vue]
    web -->|/hsa/api| api[Go API]
    api --> db[(SQLite)]
    api --> files[(Receipt files)]
    api -->|receipt + model + key| worker[Python worker]
    worker -->|443 only| models[Model APIs]
    jobs[Job queue in the API] -->|overnight| worker
    backup[Backup job] -->|encrypted| remote[(Cloud remote)]
    files --> backup
```

- **API (Go):** auth, accounts, receipts, AI settings (keys encrypted at rest),
  the job queue, spend accounting. SQLite via pure-Go `modernc.org/sqlite`;
  one replica by design ([ADR 0001](docs/adr/0001-sqlite-and-two-services.md)).
- **Worker (Python):** stateless. It receives a receipt plus the provider, model
  and key to use, and returns a structured reading and its token usage. It
  stores nothing and holds no keys; only the API can reach it.
- **Frontend:** Vue 3 and Vuetify, served by unprivileged nginx.

## Try it

The demo needs no keys: made-up receipts, three sign-ins, canned readings.

```bash
cp .env.example .env
printf 'HSA_DEMO=true\nCOOKIE_SECURE=false\n' >> .env
docker compose up -d
```

Open <http://localhost:8090/hsa/> and pick someone on the sign-in page.

### For real

1. `cp .env.example .env`, then set `HSA_MASTER_KEYS` (instructions in the file)
   and, on plain-http localhost only, `COOKIE_SECURE=false`.
2. `docker compose up -d` (add `--build` to run this checkout instead of a release)
3. `docker compose exec api /hsa-api create-admin --username you --display-name "You"`
4. Sign in, create an HSA account, and add an AI provider under
   **Administration › AI**.

To deploy on Kubernetes, see [deploy/README.md](deploy/README.md).

## Update

Each [release](https://github.com/shane-lockhoof07/hsa_tracker_app/releases) comes as three
images for PCs and ARM boards: `hsa-api`, `hsa-worker` and `hsa-frontend`, always used at the
same version.

**Administration › Updates** shows the version that runs. With an
[app-updater](https://github.com/shane-lockhoof07/updater) set up (Kubernetes), it also shows
whether there is a newer one, with a button to install it: it copies the database first and
puts the old version back if the new one isn't healthy. The button needs `HSA_UPDATER_URL` and
`HSA_UPDATER_TOKEN` (Secret `hsa-updater`).

By hand, back up first, then:

- **Docker Compose:** `git pull`, set `HSA_VERSION` in `.env`, `docker compose up -d`.
- **Kubernetes:** see [deploy/README.md](deploy/README.md#update).

The version before also runs on a database the new one has changed, so you can go back one
release.

**Back up** with Compose: `docker compose exec api /hsa-api snapshot` copies the database to
`_db/` on the `hsa-receipts` volume (a copy is also made there every night); then save that
volume and your `.env`, which holds the master key.

## Development

```bash
cd api-go && go test ./...                 # 78 tests plus a 288-case access matrix
cd service-ocr && pip install -r requirements.lock pytest pytest-asyncio && pytest
cd frontend && npm ci && npm run dev       # proxies /hsa/api to :8080
```

The API's tests include an **access matrix generated from the route table**:
every route, called as every kind of person, must answer exactly as its declared
policy says. A new route without a policy fails the build.

## Security

Receipts carry medical detail, so this is built to be exposed to the internet:

- [Threat model](docs/threat-model.md): what is protected, from whom, and how.
- [Auth and access](docs/auth-and-roles.md): sessions, CSRF, rate limits, roles.
- [AI routing](docs/ai-routing.md): providers, encrypted keys, spend limits, the
  outbound-request guard.
- [Decision records](docs/adr/).

To report a vulnerability, see [SECURITY.md](SECURITY.md).

## License

[MIT](LICENSE), for the code and documentation.
