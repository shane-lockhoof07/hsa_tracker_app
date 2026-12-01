"""Models behind an OpenAI-compatible API (ported from tbr-app).

OpenAI, OpenRouter, Gemini's OpenAI endpoint, or a local server.

Ollama, vLLM, llama.cpp's server and LM Studio all speak this dialect. Any tier can
use one, e.g. a local GPU machine for the overnight pass. Structured output
goes through `response_format: json_schema`, which Ollama honours.
"""

from __future__ import annotations

import base64
import json

import httpx

from worker.base import ProviderError, Usage, VisionRequest, VisionResult

# Local models on consumer GPUs are slow; a cold load alone can take a minute.
TIMEOUT = httpx.Timeout(300.0, connect=10.0)


class OpenAICompatibleProvider:
    kind = "openai_compatible"

    def __init__(
        self,
        base_url: str,
        api_key: str | None = None,
        *,
        http_client: httpx.AsyncClient | None = None,
    ):
        self._base = base_url.rstrip("/")
        self._headers = {"Authorization": f"Bearer {api_key}"} if api_key else {}
        self._http = http_client

    async def _post(self, path: str, body: dict) -> dict:
        client = self._http or httpx.AsyncClient(timeout=TIMEOUT, follow_redirects=False)
        try:
            response = await client.post(f"{self._base}{path}", json=body, headers=self._headers)
        except httpx.TimeoutException as exc:
            raise ProviderError("timeout") from exc
        except httpx.HTTPError as exc:
            raise ProviderError("network") from exc
        finally:
            if self._http is None:
                await client.aclose()
        if response.status_code in (401, 403):
            raise ProviderError("auth")
        if response.status_code == 404:
            raise ProviderError("model_not_found")
        if response.status_code >= 400:
            raise ProviderError("server_error" if response.status_code >= 500 else f"http_{response.status_code}")
        try:
            return response.json()
        except ValueError as exc:
            raise ProviderError("malformed_response") from exc

    async def extract(self, model: str, request: VisionRequest) -> VisionResult:
        data_url = f"data:{request.media_type};base64," + base64.b64encode(request.image).decode()
        body = {
            "model": model,
            "max_tokens": request.max_tokens,
            "messages": [
                {"role": "system", "content": request.system},
                {
                    "role": "user",
                    "content": [
                        {"type": "image_url", "image_url": {"url": data_url}},
                        {"type": "text", "text": request.prompt},
                    ],
                },
            ],
            "response_format": {
                "type": "json_schema",
                "json_schema": {"name": request.tool_name, "schema": request.schema},
            },
        }
        payload = await self._post("/chat/completions", body)
        try:
            choice = payload["choices"][0]
            content = choice["message"]["content"]
            data = json.loads(content) if isinstance(content, str) else content
        except (KeyError, IndexError, TypeError, ValueError) as exc:
            raise ProviderError("malformed_response") from exc
        if choice.get("finish_reason") == "length":
            raise ProviderError("truncated")
        usage = payload.get("usage") or {}
        return VisionResult(
            data=data if isinstance(data, dict) else {},
            usage=Usage(
                input_tokens=int(usage.get("prompt_tokens") or 0),
                output_tokens=int(usage.get("completion_tokens") or 0),
            ),
            model=payload.get("model") or model,
        )

    async def test(self, model: str) -> None:
        body = {"model": model, "max_tokens": 1, "messages": [{"role": "user", "content": "ping"}]}
        await self._post("/chat/completions", body)
