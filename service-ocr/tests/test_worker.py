"""The worker: image handling, providers, the reading, and the HTTP surface.

No network and no key: providers talk to mock transports."""

import asyncio
import io
import json
import os
import subprocess
import sys
import threading

import httpx
import httpx2
import pytest
from fastapi.testclient import TestClient
from PIL import Image

import main
from worker import images, receipt
from worker.anthropic_provider import FALLBACK_BETA, AnthropicProvider
from worker.base import ProviderError, Usage, VisionResult
from worker.model_hub import ModelHubProvider
from worker.openai_compat import OpenAICompatibleProvider
from worker.tesseract_provider import parse_text

KEY = "sk-ant-api03-THIS-IS-A-FAKE-TEST-KEY-abcd"  # gitleaks:allow


def png(w=40, h=30, mode="RGB") -> bytes:
    buf = io.BytesIO()
    Image.new(mode, (w, h)).save(buf, format="PNG")
    return buf.getvalue()


PDF = b"%PDF-1.4\n1 0 obj<<>>endobj\ntrailer<<>>\n%%EOF"

TOOL_INPUT = {
    "vendor": "CVS Pharmacy",
    "date": "03/15/2026",
    "receipt_total": 30.00,
    "sales_tax": 2.00,
    "line_items": [
        {"description": "Ibuprofen", "amount": 10.00, "hsa_qualified": True, "reason": "OTC drug"},
        {"description": "Snacks", "amount": 18.00, "hsa_qualified": False, "reason": "food"},
    ],
    "raw_text": "CVS ... TOTAL 30.00",
    "confidence": 0.9,
}


def anthropic_reply(content, stop="tool_use", model="claude-haiku-5-5"):
    return {"id": "msg_1", "type": "message", "role": "assistant", "model": model, "content": content,
            "stop_reason": stop, "stop_sequence": None, "usage": {"input_tokens": 1200, "output_tokens": 300}}


class Capture:
    def __init__(self, status=200, body=None):
        self.requests, self.status, self.body = [], status, body

    def __call__(self, req):
        self.requests.append(req)
        lib = httpx2 if type(req).__module__.startswith("httpx2") else httpx
        return lib.Response(self.status, json=self.body)


def anthropic(cap):
    return AnthropicProvider(KEY, http_client=httpx2.AsyncClient(transport=httpx2.MockTransport(cap)))


# --------------------------------------------------------------- images --

def test_images_are_normalised_to_jpeg():
    data, mt = images.prepare(png(), pdf_ok=False)
    assert mt == "image/jpeg" and data[:3] == b"\xff\xd8\xff"


def test_pdf_passes_through_only_when_the_provider_reads_pdfs():
    assert images.prepare(PDF, pdf_ok=True) == (PDF, "application/pdf")


@pytest.mark.parametrize("bad", [b"", b"MZ\x90\x00not an image", b"<svg onload=alert(1)>"])
def test_non_images_are_refused(bad):
    with pytest.raises(images.BadUpload):
        images.prepare(bad, pdf_ok=True)


def test_decompression_bombs_are_refused():
    bomb = png(8000, 7000, mode="1")  # 56 MP, a few KB compressed
    assert len(bomb) < 200_000
    with pytest.raises(images.BadUpload):
        images.prepare(bomb, pdf_ok=False)


# ------------------------------------------------------------- providers --

async def test_anthropic_reads_pdfs_as_documents_with_fallbacks_and_effort():
    cap = Capture(body=anthropic_reply([{"type": "tool_use", "id": "t1", "name": "record_receipt", "input": TOOL_INPUT}],
                                       model="claude-sonnet-5-5"))
    out = await receipt.read({"kind": "anthropic", "model": "claude-sonnet-5-5", "effort": "high"}, PDF,
                             provider=anthropic(cap))
    body = json.loads(cap.requests[0].content)
    assert body["messages"][0]["content"][0]["type"] == "document"
    assert body["output_config"] == {"effort": "high"} and body["fallbacks"] == "default"
    assert FALLBACK_BETA in cap.requests[0].headers.get("anthropic-beta", "")
    assert body["tools"][0]["name"] == "record_receipt" and body["tool_choice"] == {"type": "auto"}
    # Bearer or x-api-key; either way the key never appears in the body.
    assert KEY not in cap.requests[0].content.decode()
    assert out["usage"] == {"input_tokens": 1200, "output_tokens": 300}
    assert out["model"] == "claude-sonnet-5-5" and out["prompt_version"] == receipt.PROMPT_VERSION


async def test_anthropic_errors_and_refusals_are_categories():
    for status, cls in [(401, "auth"), (404, "model_not_found"), (429, "rate_limited"), (500, "server_error")]:
        cap = Capture(status=status, body={"type": "error", "error": {"type": "x", "message": KEY}})
        with pytest.raises(ProviderError) as e:
            await receipt.read({"kind": "anthropic", "model": "claude-haiku-5-5"}, png(), provider=anthropic(cap))
        assert e.value.error_class == cls and KEY not in str(e.value)
    cap = Capture(body=anthropic_reply([], stop="refusal"))
    with pytest.raises(ProviderError) as e:
        await receipt.read({"kind": "anthropic", "model": "claude-haiku-5-5"}, png(), provider=anthropic(cap))
    assert e.value.error_class == "refused"


async def test_openai_compatible_gets_an_image_and_a_schema():
    body = {"model": "llava", "choices": [{"message": {"content": json.dumps(TOOL_INPUT)}, "finish_reason": "stop"}],
            "usage": {"prompt_tokens": 50, "completion_tokens": 20}}
    cap = Capture(body=body)
    p = OpenAICompatibleProvider("http://ollama:11434/v1", http_client=httpx.AsyncClient(transport=httpx.MockTransport(cap)))
    out = await receipt.read({"kind": "openai_compatible", "model": "llava"}, png(), provider=p)
    sent = json.loads(cap.requests[0].content)
    assert sent["response_format"]["type"] == "json_schema"
    assert sent["messages"][1]["content"][0]["image_url"]["url"].startswith("data:image/jpeg;base64,")
    assert out["result"]["hsa_status"] == "Partially" and out["usage"]["input_tokens"] == 50


def hub(cap, priority="bulk"):
    return ModelHubProvider("http://api.model-hub.svc.cluster.local:8080/", "mh_fake", priority=priority,
                            http_client=httpx.AsyncClient(transport=httpx.MockTransport(cap)))


OK_REPLY = {"model": "qwen3.5:9b", "choices": [{"message": {"content": json.dumps(TOOL_INPUT)}, "finish_reason": "stop"}],
            "usage": {"prompt_tokens": 50, "completion_tokens": 20}}


async def test_model_hub_queues_with_priority_and_no_thinking_at_low_effort():
    cap = Capture(body=OK_REPLY)
    spec = {"kind": "model_hub", "model": "qwen3.5:9b", "effort": "low"}
    out = await receipt.read(spec, png(), provider=hub(cap, "interactive"))
    req = cap.requests[0]
    sent = json.loads(req.content)
    assert str(req.url) == "http://api.model-hub.svc.cluster.local:8080/v1/chat/completions"
    assert req.headers["authorization"] == "Bearer mh_fake"
    assert req.headers["x-model-hub-priority"] == "interactive" and req.headers["x-model-hub-kind"] == "read_receipt"
    assert sent["reasoning_effort"] == "none" and sent["max_tokens"] == 4096
    assert sent["response_format"]["type"] == "json_schema"
    assert out["result"]["hsa_status"] == "Partially"


async def test_model_hub_thinking_gets_room_and_bad_priorities_are_bulk():
    cap = Capture(body=OK_REPLY)
    await receipt.read({"kind": "model_hub", "model": "qwen3.5:35b", "effort": "max"}, png(), provider=hub(cap, "now!"))
    sent = json.loads(cap.requests[0].content)
    assert sent["reasoning_effort"] == "high" and sent["max_tokens"] >= 16384
    assert cap.requests[0].headers["x-model-hub-priority"] == "bulk"
    cap = Capture(body=OK_REPLY)
    await receipt.read({"kind": "model_hub", "model": "qwen3.5:9b"}, png(), provider=hub(cap))
    assert "reasoning_effort" not in json.loads(cap.requests[0].content)


@pytest.mark.parametrize("status,cls", [(504, "queue_busy"), (503, "queue_busy"), (404, "model_not_found"),
                                        (401, "auth"), (502, "server_error")])
async def test_model_hub_errors(status, cls):
    with pytest.raises(ProviderError) as e:
        await receipt.read({"kind": "model_hub", "model": "m"}, png(), provider=hub(Capture(status=status, body={})))
    assert e.value.error_class == cls


async def test_model_hub_wait_running_out_is_busy_not_broken():
    def slow(req):
        raise httpx.ReadTimeout("queued too long", request=req)

    with pytest.raises(ProviderError) as e:
        await receipt.read({"kind": "model_hub", "model": "m"}, png(), provider=hub(slow))
    assert e.value.error_class == "queue_busy"


async def test_model_hub_test_lists_models_without_running_one():
    cap = Capture(body={"object": "list", "data": [{"id": "qwen3.5:9b"}, {"id": "nomic-embed-text:latest"}]})
    p = hub(cap)
    await p.test("qwen3.5:9b")
    await p.test("nomic-embed-text")
    with pytest.raises(ProviderError) as e:
        await p.test("llama9:400b")
    assert e.value.error_class == "model_not_found"
    assert {r.method for r in cap.requests} == {"GET"} and str(cap.requests[0].url).endswith("/v1/models")


def test_model_hub_specs_need_a_url_and_token():
    for bad in [{"kind": "model_hub", "api_key": "t"}, {"kind": "model_hub", "base_url": "http://h"}]:
        with pytest.raises(ProviderError):
            receipt.make_provider(bad)
    p = receipt.make_provider({"kind": "model_hub", "base_url": "http://h:8080", "api_key": "t", "priority": "interactive"})
    assert p.kind == "model_hub" and p.timeout.read == 300.0


# --------------------------------------------------------------- reading --

class FakeProvider:
    kind, reads_pdf = "anthropic", True

    def __init__(self, data):
        self.data = data

    async def extract(self, model, request):
        return VisionResult(data=self.data, usage=Usage(10, 5), model=model, text="this is not a receipt")


async def test_a_mixed_basket_is_partially_qualified():
    out = await receipt.read({"kind": "anthropic", "model": "m"}, png(), provider=FakeProvider(dict(TOOL_INPUT)))
    r = out["result"]
    # $10 qualified of $28 pre-tax, plus that share of $2 tax.
    assert r["hsa_status"] == "Partially" and r["amount"] == pytest.approx(10.71, abs=0.01)
    assert r["vendor"] == "CVS Pharmacy" and r["date"] == "03/15/2026" and len(r["line_items"]) == 2


async def test_a_prose_answer_is_not_a_reading():
    with pytest.raises(ProviderError) as e:
        await receipt.read({"kind": "anthropic", "model": "m"}, png(), provider=FakeProvider(None))
    assert e.value.error_class == "no_reading"


def test_tesseract_text_parsing():
    r = parse_text("CVS/pharmacy\n03/15/26\nIBUPROFEN 9.99\nTOTAL $12.34\n")
    assert r["vendor"] == "CVS" and r["date"] == "03/15/2026" and r["receipt_total"] == 12.34


def test_specs_are_validated():
    for bad in [{"kind": "anthropic"}, {"kind": "gpt"}, {}]:
        with pytest.raises(ProviderError):
            receipt.make_provider(bad) if bad.get("kind") == "anthropic" else receipt.make_provider(bad)


# ------------------------------------------------------------------ HTTP --

client = TestClient(main.app)


def test_http_read_and_error_mapping(monkeypatch):
    async def fake_read(spec, data):
        if spec["model"] == "refuse":
            raise ProviderError("refused")
        if spec["model"] == "busy":
            raise ProviderError("queue_busy")
        if spec["model"] == "down":
            raise ProviderError("network", "details with " + KEY)
        return {"result": {"vendor": "x"}, "usage": {}, "model": spec["model"], "prompt_version": "v"}

    monkeypatch.setattr(receipt, "read", fake_read)
    files = {"file": ("r.png", png(), "image/png")}
    ok = client.post("/v1/read", files=files, data={"spec": json.dumps({"kind": "anthropic", "model": "m"})})
    assert ok.status_code == 200 and ok.json()["result"]["vendor"] == "x"
    assert client.post("/v1/read", files=files, data={"spec": json.dumps({"kind": "anthropic", "model": "refuse"})}).status_code == 422
    down = client.post("/v1/read", files=files, data={"spec": json.dumps({"kind": "anthropic", "model": "down"})})
    assert down.status_code == 502 and down.json() == {"error_class": "network"} and KEY not in down.text
    assert client.post("/v1/read", files=files, data={"spec": "not json"}).status_code == 400
    assert client.post("/v1/read", files=files, data={"spec": json.dumps({"kind": "evil"})}).status_code == 400
    busy = client.post("/v1/read", files=files, data={"spec": json.dumps({"kind": "model_hub", "model": "busy"})})
    assert busy.status_code == 503 and busy.json() == {"error_class": "queue_busy"}


def test_no_docs_endpoints_and_health():
    assert client.get("/docs").status_code == 404 and client.get("/openapi.json").status_code == 404
    assert client.get("/health").json()["prompt_version"] == receipt.PROMPT_VERSION


# ---------------------------------------------------- memory and waiting --

def photo(w, h, *, turned=False, fmt="JPEG") -> bytes:
    image = Image.new("RGB", (w, h), "white")
    image.paste("red", (0, 0, w // 2, h // 2))  # one corner, to see the turn
    exif = Image.Exif()
    if turned:
        exif[0x0112] = 6  # taken sideways: turn it 90 degrees clockwise
    buf = io.BytesIO()
    image.save(buf, format=fmt, exif=exif)
    return buf.getvalue()


def corners(data: bytes):
    image = Image.open(io.BytesIO(data))
    w, h = image.size
    points = [(w // 4, h // 4), (3 * w // 4, h // 4), (w // 4, 3 * h // 4), (3 * w // 4, 3 * h // 4)]
    return image.size, ["red" if image.getpixel(p)[1] < 128 else "white" for p in points]


@pytest.mark.parametrize("size", [(3000, 2000), (6000, 4000)])  # the second decodes at half size
def test_photos_are_turned_and_shrunk(size):
    assert corners(images.prepare(photo(*size), pdf_ok=False)[0]) == ((2048, 1365), ["red", "white", "white", "white"])
    turned = images.prepare(photo(*size, turned=True), pdf_ok=False)[0]
    assert corners(turned) == ((1365, 2048), ["white", "red", "white", "white"])


def test_small_and_odd_images_keep_their_size():
    for mode in ("1", "L", "LA", "P", "RGBA", "RGB"):
        out, _ = images.prepare(png(300, 200, mode), pdf_ok=False)
        assert Image.open(io.BytesIO(out)).size == (300, 200)


def test_a_large_photo_is_never_decoded_whole(monkeypatch):
    decoded = []
    monkeypatch.setattr(images.ImageOps, "exif_transpose", lambda i: decoded.append(i.size) or i)
    load = Image.Image.thumbnail
    monkeypatch.setattr(Image.Image, "thumbnail", lambda self, s, *a, **k: decoded.append(self.size) or load(self, s, *a, **k))
    images.prepare(photo(8000, 6000), pdf_ok=False)
    assert decoded[0] == (4000, 3000) and max(decoded[1:]) <= (2048, 2048)


def test_preview_is_a_small_jpeg():
    got = client.post("/v1/preview", content=photo(4000, 3000, turned=True))
    assert got.status_code == 200 and got.headers["content-type"] == "image/jpeg"
    assert corners(got.content) == ((1200, 1600), ["white", "red", "white", "white"])
    for bad in (b"", b"<svg onload=alert(1)>", PDF, b"\xff\xd8\xff" + bytes(images.MAX_BYTES)):
        assert client.post("/v1/preview", content=bad).status_code == 400


def test_the_anthropic_sdk_loads_only_when_used():
    code = "import sys, main; sys.exit('anthropic' in sys.modules)"
    assert subprocess.run([sys.executable, "-c", code], cwd=os.path.dirname(main.__file__)).returncode == 0
    assert receipt.make_provider({"kind": "anthropic", "api_key": KEY}).kind == "anthropic"


async def test_other_requests_are_answered_while_a_photo_is_decoded(monkeypatch):
    begun, go_on = threading.Event(), threading.Event()

    def slow(data, *, pdf_ok):
        begun.set()
        assert go_on.wait(10)
        raise images.BadUpload("enough")

    monkeypatch.setattr(images, "prepare", slow)
    async with httpx.AsyncClient(transport=httpx.ASGITransport(app=main.app), base_url="http://worker") as http:
        spec = {"kind": "openai_compatible", "model": "m", "base_url": "http://127.0.0.1:1"}
        reading = asyncio.create_task(http.post("/v1/read", files={"file": ("r.png", png())}, data={"spec": json.dumps(spec)}))
        while not begun.is_set():
            await asyncio.sleep(0.01)
        assert (await http.get("/health")).status_code == 200
        assert not reading.done()
        go_on.set()
        assert (await reading).status_code == 400
