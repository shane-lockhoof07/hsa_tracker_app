"""Local models through model-hub, the home's GPU queue.

model-hub runs every local model call one at a time on the GPU machine,
waking it when needed, and logs each call as a job on its dashboard. Its
`/v1/chat/completions` speaks the OpenAI dialect, queues the call and
answers once it has run, so this is the OpenAI-compatible provider plus:

- the queue priority (`interactive` when a person is waiting at an upload,
  `bulk` for the overnight pass) and the job kind, as headers;
- thinking control for thinking models (qwen3.5): the tier's effort becomes
  `reasoning_effort`, and `low` turns thinking off;
- a wait that fits the queue. If it runs out, the reading is `queue_busy`,
  not an error: model-hub withdraws a request that hasn't started when the
  client goes away, and the API tries again later;
- a provider test that lists the served models instead of running one, so
  it never wakes the GPU machine.

Contract: model-hub's docs/INTEGRATION.md ("The GPU queue").
"""

from __future__ import annotations

import httpx

from worker.base import ProviderError, VisionRequest
from worker.openai_compat import OpenAICompatibleProvider

JOB_KIND = "read_receipt"

# A person waits at an upload: the API's own timeout and the web proxy's
# (6 minutes) are longer. A bulk reading waits longer, but under the API's
# client timeout (9 minutes) and the job lease (10).
TIMEOUTS = {
    "interactive": httpx.Timeout(300.0, connect=10.0),
    "bulk": httpx.Timeout(480.0, connect=10.0),
}

# effort -> reasoning_effort. "low" is the fast tier's default: no thinking.
REASONING = {"low": "none", "medium": "medium", "high": "high", "xhigh": "high", "max": "high"}

# Thinking counts against max_tokens; leave room for it and the answer.
THINKING_MAX_TOKENS = 16384


class ModelHubProvider(OpenAICompatibleProvider):
    kind = "model_hub"
    timeout_class = "queue_busy"

    def __init__(
        self,
        base_url: str,
        api_key: str | None,
        *,
        priority: str = "bulk",
        http_client: httpx.AsyncClient | None = None,
    ):
        if priority not in TIMEOUTS:
            priority = "bulk"
        super().__init__(base_url.rstrip("/") + "/v1", api_key, http_client=http_client)
        self.timeout = TIMEOUTS[priority]
        self._headers = {**self._headers, "X-Model-Hub-Priority": priority, "X-Model-Hub-Kind": JOB_KIND}

    @staticmethod
    def _status_class(status: int) -> str:
        # 504: model-hub gave up after an hour in the queue. 503: it is
        # starting up, or its queue is off. Either way, try again later.
        if status in (503, 504):
            return "queue_busy"
        return OpenAICompatibleProvider._status_class(status)

    def _body(self, model: str, request: VisionRequest) -> dict:
        body = super()._body(model, request)
        effort = REASONING.get(request.effort or "")
        if effort:
            body["reasoning_effort"] = effort
            if effort != "none":
                body["max_tokens"] = max(request.max_tokens, THINKING_MAX_TOKENS)
        return body

    async def test(self, model: str) -> None:
        payload = await self._send("GET", "/models")
        try:
            served = {m["id"] for m in payload.get("data") or []}
        except (TypeError, KeyError) as exc:
            raise ProviderError("malformed_response") from exc
        if model not in served and f"{model}:latest" not in served:
            raise ProviderError("model_not_found")
