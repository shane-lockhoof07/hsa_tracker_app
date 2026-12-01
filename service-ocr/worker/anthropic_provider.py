"""Claude, through the official Anthropic SDK (ported from tbr-app).

Receipts differ from tbr's screenshots in one way: a PDF (an EOB, a pharmacy
statement) goes to Claude as a document block, so every page is read.
"""

from __future__ import annotations

import base64

import anthropic
import httpx2

from worker.base import ProviderError, Refused, Usage, VisionRequest, VisionResult

TIMEOUT = 90.0
# Thinking is on by default on current models and counts against max_tokens,
# so this leaves real room; only tokens actually generated are billed.
DEFAULT_MAX_TOKENS = 16000

# Models that take the server-side refusal fallback ("default" routing picks
# the fallback model by refusal category).
FALLBACK_MODELS = {
    "claude-fable-5-2",
    "claude-fable-5-1",
    "claude-opus-5-5",
    "claude-opus-5",
    "claude-sonnet-5-5",
}
FALLBACK_BETA = "server-side-fallback-2026-07-01"
# Models that reject `output_config.effort`.
NO_EFFORT = {"claude-haiku-4-5"}


def _error(exc: Exception) -> ProviderError:
    """Map SDK errors to short categories. Messages are not passed through:
    they can echo request details, and these end up in logs and the UI."""
    mapping = [
        (anthropic.AuthenticationError, "auth"),
        (anthropic.PermissionDeniedError, "permission"),
        (anthropic.NotFoundError, "model_not_found"),
        (anthropic.RateLimitError, "rate_limited"),
        (anthropic.BadRequestError, "bad_request"),
        (anthropic.APITimeoutError, "timeout"),
        (anthropic.APIConnectionError, "network"),
    ]
    for cls, name in mapping:
        if isinstance(exc, cls):
            return ProviderError(name)
    if isinstance(exc, anthropic.APIStatusError):
        return ProviderError("server_error" if exc.status_code >= 500 else f"http_{exc.status_code}")
    return ProviderError("unexpected")


class AnthropicProvider:
    kind = "anthropic"
    reads_pdf = True

    def __init__(self, api_key: str, base_url: str | None = None, *, http_client: httpx2.AsyncClient | None = None):
        self._client = anthropic.AsyncAnthropic(
            api_key=api_key, base_url=base_url or None, timeout=TIMEOUT, max_retries=2, http_client=http_client
        )

    async def extract(self, model: str, request: VisionRequest) -> VisionResult:
        source = {
            "type": "base64",
            "media_type": request.media_type,
            "data": base64.standard_b64encode(request.image).decode(),
        }
        block = {"type": "document" if request.media_type == "application/pdf" else "image", "source": source}
        params = dict(
            model=model,
            max_tokens=max(request.max_tokens, DEFAULT_MAX_TOKENS),
            system=request.system,
            tools=[{"name": request.tool_name, "description": request.tool_description, "input_schema": request.schema}],
            # `auto`, not a forced tool: forced tool_choice is rejected on
            # current models. The prompt says to call the tool.
            tool_choice={"type": "auto"},
            messages=[{"role": "user", "content": [block, {"type": "text", "text": request.prompt}]}],
        )
        if request.effort and model not in NO_EFFORT:
            params["output_config"] = {"effort": request.effort}

        fallback = request.fallback or "default"
        try:
            if model in FALLBACK_MODELS and fallback != "off":
                response = await self._client.beta.messages.create(
                    **params,
                    betas=[FALLBACK_BETA],
                    fallbacks="default" if fallback == "default" else [{"model": fallback}],
                )
            else:
                response = await self._client.messages.create(**params)
        except anthropic.APIError as exc:
            raise _error(exc) from exc

        if response.stop_reason == "refusal":
            raise Refused()
        if response.stop_reason == "max_tokens":
            raise ProviderError("truncated", "the response hit max_tokens")
        usage = Usage(
            input_tokens=(response.usage.input_tokens or 0)
            + (getattr(response.usage, "cache_read_input_tokens", 0) or 0)
            + (getattr(response.usage, "cache_creation_input_tokens", 0) or 0),
            output_tokens=response.usage.output_tokens or 0,
        )
        for b in response.content:
            if b.type == "tool_use" and b.name == request.tool_name:
                return VisionResult(data=dict(b.input), usage=usage, model=response.model)
        text = " ".join(b.text for b in response.content if b.type == "text")
        return VisionResult(data=None, usage=usage, model=response.model, text=text)

    async def test(self, model: str) -> None:
        """Checks the key and that the model exists, without spending tokens."""
        try:
            await self._client.models.retrieve(model)
        except anthropic.APIError as exc:
            raise _error(exc) from exc
