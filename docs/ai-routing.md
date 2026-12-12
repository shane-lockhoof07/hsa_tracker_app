# AI routing

Every model call goes through one place: the API names a **route**
(`read_receipt`) and a **tier**; which provider and model answer is
configuration, changed in **Administration › AI**, no redeploy.

## Tiers and policies

| Tier | Meant for | Default |
|---|---|---|
| fast | the answer at upload | `claude-haiku-5-5`, effort low |
| strong | the overnight check | `claude-sonnet-5-5`, effort high |

| Policy | What happens |
|---|---|
| `fast_then_refine` (default) | Fast at upload; the strong tier re-reads it overnight. |
| `strong_only` | Strong at upload; nothing overnight. |
| `fast_only` | Fast at upload; nothing overnight. |

Per tier you choose a provider, a model, an effort, and (Anthropic only) what
happens if the model declines: Automatic, a named fallback model, or Off.
Settings come from the database, else `ANTHROPIC_API_KEY` in the environment,
else nothing (uploads then say how to configure it).

## Providers

| Kind | Covers |
|---|---|
| `anthropic` | Claude through the official SDK: tool-schema output, effort, refusal fallbacks, PDFs read whole. |
| `model_hub` | Local models on the home GPU, through [model-hub](#local-models-through-model-hub)'s queue. PDFs are rendered to their first page. |
| `openai_compatible` | OpenAI, OpenRouter, Gemini's OpenAI endpoint, or a local Ollama / vLLM / llama.cpp server. PDFs are rendered to their first page. |
| `tesseract` | Plain OCR, no key, no network: reads the total, can't classify items. |

Keys are sealed with AES-256-GCM (bound to their row, versioned for
rotation: add `2:<key>` to `HSA_MASTER_KEYS`, restart, run `hsa-api
reencrypt`, retire `1:`). The UI shows only the last four characters.

### Local models through model-hub

model-hub runs the home's local models one at a time on the GPU machine. It
wakes the machine when needed, groups calls by model, and logs every call on
its dashboard. The app sends readings to its OpenAI-compatible
`/v1/chat/completions`, which queues each call and answers once it has run.
model-hub's `docs/INTEGRATION.md` is the contract.

1. In model-hub: `model-hub client-add hsa --role app`. It prints the token
   once.
2. In **Administration › AI**: add a provider of kind *model-hub*, paste the
   token, and leave the base URL blank for the in-cluster default
   (`http://api.model-hub.svc.cluster.local:8080`). **Test** checks that
   model-hub serves the model. It only lists models, so it never wakes the
   GPU.
3. Point a tier (or both) at it, with a vision model the queue serves. For
   example, fast `gemma4:26b` at effort *low*, and strong `qwen3.5:35b` at
   *high*. Big models run only in model-hub's big-model window (23:00–06:00),
   which covers the default overnight window.

| | How it's sent |
|---|---|
| Priority | `interactive` when a person is waiting (an upload), `bulk` for the overnight pass. |
| Effort | Becomes `reasoning_effort` for thinking models: `low` turns thinking off, `medium`/`high` pass through, `xhigh`/`max` are `high`. With thinking on, `max_tokens` is raised to 16k, because thinking counts against it. |
| Job | Each call shows on model-hub's dashboard as kind `read_receipt`. |
| Waiting | An upload waits up to 5 minutes and a bulk reading up to 8. If the wait runs out, or model-hub answers 503/504, the reading is `queue_busy`. An upload then says "busy, try again in a few minutes", and the overnight job retries in 30 minutes without using one of its 3 attempts. A request that hasn't started is withdrawn when the app stops waiting. |

Local calls cost nothing, so monthly limits don't apply to them. Their
tokens are still recorded.

Network: the base manifests already allow it. The namespace carries
`model-hub.client: "true"`, the worker has an egress rule to model-hub's pods
on 8080, and the API's `OUTBOUND_ALLOW_HOSTS` lists
`api.model-hub.svc.cluster.local`. Where model-hub isn't installed, these
match nothing.

### Another local model

Add an `openai_compatible` provider with its base URL. Private addresses are
refused unless the host is listed in `OUTBOUND_ALLOW_HOSTS`, and in Kubernetes
the worker's NetworkPolicy needs an egress rule for it: both deliberately set
by the deployment, not the UI.

## The worker

The Python worker is stateless. For each reading the API sends the file plus
the provider, model and key; the worker returns the structured reading and its
token usage:

```
POST /v1/read   multipart: file, spec={kind, base_url, api_key, model, effort, fallback}
→ {result: {vendor, date, amount, hsa_status, line_items[], confidence, ...},
   usage: {input_tokens, output_tokens}, model, prompt_version}
```

The prompt carries the eligibility rules (IRS Publication 502); the model fills
in a tool schema, so nothing is parsed out of prose. The worker sums the
eligible lines and apportions tax: a mixed pharmacy run is stored as
**Partially**, with only the eligible amount.

## Fast, then refine

1. Upload: the fast reading is stored as **reading 1**; under 75% confidence
   the receipt is flagged. A job is queued.
2. The job runs inside the overnight window (set in the UI, with its time
   zone), or once its 48-hour deadline passes.
3. The strong reading is stored as the next reading, then reconciled:

| | Result |
|---|---|
| Agrees | Flag cleared; confidence updated. |
| Disagrees, nobody touched the receipt | The strong reading wins, flagged *refined* (the file moves if the year changed). |
| Disagrees, a person confirmed or edited it | Nothing changes. The strong reading becomes a **suggestion** to accept or dismiss. |

Every reading is kept, with its model, prompt version and cost.

## Labels

What people say becomes training data:

- *confirmed*: the reading (or an item) was right
- *corrected*: a field was wrong, with before and after
- *false positive* / *false negative*: an item wrongly called (not) eligible

`hsa-api export-labels --out DIR` writes a JSONL file with every labelled
receipt's readings and labels, and copies its image.

## Cost and limits

Every call is recorded (`ai_calls`): tier, provider, model, tokens, latency,
outcome and estimated cost in micro-dollars. Prices live in
`internal/ai/pricing.go`; an unknown model is charged at the highest known
rate. Each person has a monthly limit (default $5, adjustable per person),
checked before the call; overnight work over the limit waits a day.
