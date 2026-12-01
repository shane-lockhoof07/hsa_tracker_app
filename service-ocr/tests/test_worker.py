"""The worker: image handling, providers, the reading, and the HTTP surface.

No network and no key: providers talk to mock transports."""

import io
import json

import httpx
import httpx2
import pytest
from fastapi.testclient import TestClient
from PIL import Image

import main
from worker import images, receipt
from worker.anthropic_provider import FALLBACK_BETA, AnthropicProvider
from worker.base import ProviderError, Usage, VisionResult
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


def test_no_docs_endpoints_and_health():
    assert client.get("/docs").status_code == 404 and client.get("/openapi.json").status_code == 404
    assert client.get("/health").json()["prompt_version"] == receipt.PROMPT_VERSION
