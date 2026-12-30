"""The receipt-reading worker.

Stateless: the API sends the receipt together with the provider, model and
key to use, and gets back the structured reading and its token usage. It
stores nothing and holds no keys of its own. Only the API can reach it (see
the NetworkPolicy), and it reaches only the model providers.

    POST /v1/read     multipart: file=<receipt>, spec=<JSON>
    POST /v1/preview  the receipt as the body; answers a small JPEG to show
    POST /v1/test     JSON spec: checks a key and model without reading anything
    GET  /health
"""

from __future__ import annotations

import asyncio
import json
import logging

from fastapi import FastAPI, File, Form, Request, UploadFile
from fastapi.responses import JSONResponse, Response

from worker import images, receipt
from worker.base import ProviderError
from worker.images import MAX_BYTES, BadUpload

log = logging.getLogger("worker")
KINDS = ("anthropic", "openai_compatible", "model_hub", "tesseract")
app = FastAPI(title="hsa receipt worker", docs_url=None, redoc_url=None, openapi_url=None)


def _spec(raw: str) -> dict:
    try:
        spec = json.loads(raw)
    except ValueError as exc:
        raise BadUpload("spec is not JSON") from exc
    if not isinstance(spec, dict) or spec.get("kind") not in KINDS:
        raise BadUpload("spec.kind must be one of " + ", ".join(KINDS))
    if spec["kind"] != "tesseract" and not spec.get("model"):
        raise BadUpload("spec.model is required")
    return spec


def _provider_error(exc: ProviderError) -> JSONResponse:
    # Short categories only: provider messages can echo request details.
    status = 422 if exc.error_class in ("refused", "no_reading") else 503 if exc.error_class == "queue_busy" else 502
    log.warning("provider error: %s", exc.error_class)
    return JSONResponse({"error_class": exc.error_class}, status_code=status)


@app.post("/v1/read")
async def read(file: UploadFile = File(...), spec: str = Form(...)):
    try:
        s = _spec(spec)
        data = await file.read(MAX_BYTES + 1)
        return await receipt.read(s, data)
    except BadUpload as exc:
        return JSONResponse({"error_class": "bad_upload", "detail": str(exc)}, status_code=400)
    except ProviderError as exc:
        return _provider_error(exc)


@app.post("/v1/preview")
async def preview(request: Request):
    data = bytearray()
    async for chunk in request.stream():
        data += chunk
        if len(data) > MAX_BYTES:
            break
    try:
        small = await asyncio.to_thread(images.preview, bytes(data))
    except BadUpload as exc:
        return JSONResponse({"error_class": "bad_upload", "detail": str(exc)}, status_code=400)
    return Response(small, media_type="image/jpeg")


@app.post("/v1/test")
async def test(spec: dict):
    try:
        await receipt.test(_spec(json.dumps(spec)))
        return {"ok": True}
    except BadUpload as exc:
        return JSONResponse({"error_class": "bad_request", "detail": str(exc)}, status_code=400)
    except ProviderError as exc:
        return _provider_error(exc)


@app.get("/health")
async def health():
    return {"status": "healthy", "prompt_version": receipt.PROMPT_VERSION}
