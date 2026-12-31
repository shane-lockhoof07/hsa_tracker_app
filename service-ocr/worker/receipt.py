"""Reading one receipt: the prompt, the schema, and the summary.

The classification rules are the ones tuned in the Postgres-era service
(IRS Publication 502); the model now fills in a tool schema instead of
returning free-form JSON, so there is nothing to parse out of prose.
"""

from __future__ import annotations

import asyncio
import os

from qualification import log_classification, summarize_qualification
from worker import images
from worker.base import ProviderError, VisionRequest
from worker.model_hub import ModelHubProvider
from worker.openai_compat import OpenAICompatibleProvider
from worker.tesseract_provider import TesseractProvider

# Bump when the prompt or schema changes: every reading records it.
PROMPT_VERSION = "2026-11-30.1"

SYSTEM = (
    "You read receipts, pharmacy statements and explanation-of-benefits documents "
    "for a household's Health Savings Account records. You extract exactly what is "
    "printed and classify each line item. Call record_receipt once with the result."
)

PROMPT = """Read this document and record it with the record_receipt tool.

Analyze this receipt and extract each line item, classifying
which ones are HSA (Health Savings Account) eligible under IRS Publication 502.

CLASSIFICATION RULES:
- Qualified: prescriptions, OTC medicines and drugs, first aid supplies, bandages,
  thermometers, blood pressure monitors, diabetic supplies, contact lens solution,
  reading glasses, sunscreen SPF 15+, menstrual products, condoms, pregnancy tests,
  braces and supports, heating pads, crutches, nursing/breastfeeding supplies.
- Not qualified: food and groceries, drinks, vitamins and general supplements taken
  for general health, cosmetics, toiletries (shampoo, soap, toothpaste, deodorant),
  household goods, paper goods, cleaning products, tobacco, alcohol, gift cards,
  electronics, clothing.
- Vitamins and supplements are NOT qualified unless the receipt itself shows they
  were prescribed to treat a specific diagnosed condition.
- Toiletries are not qualified even when sold in a pharmacy. Medicated versions
  treating a specific condition (e.g. antifungal, medicated acne treatment,
  dandruff shampoo) ARE qualified.
- Many pharmacy receipts print an "F" or "FSA" flag beside eligible items. When
  such a marker is present, trust it over the rules above.
- If you cannot tell what an item is from an abbreviated description, set
  hsa_qualified false and say so in reason. Do not guess -- an item wrongly
  claimed is a tax problem for the user; one wrongly excluded is easily fixed
  by hand.

AMOUNTS:
- Each line item amount is the price actually charged for that item, after any
  discount or coupon printed against it.
- Do NOT include sales tax as a line item. Tax on qualified medical items is
  itself qualified, so return it separately as sales_tax if the receipt shows
  it; omit the field when there is none.
- receipt_total is the final amount paid for the whole receipt, tax included.
  It is used only as a sanity check -- extract it as printed."""

SCHEMA = {
    "type": "object",
    "properties": {
        "vendor": {"type": "string", "description": "Store, pharmacy or provider name"},
        "date": {"type": "string", "description": "Date of service or purchase, MM/DD/YYYY"},
        "receipt_total": {"type": "number", "description": "Final amount paid, tax included, as printed"},
        "sales_tax": {"type": "number", "description": "Sales tax, if printed; omit otherwise"},
        "line_items": {
            "type": "array",
            "items": {
                "type": "object",
                "properties": {
                    "description": {"type": "string"},
                    "amount": {"type": "number"},
                    "hsa_qualified": {"type": "boolean"},
                    "reason": {"type": "string"},
                },
                "required": ["description", "amount", "hsa_qualified", "reason"],
            },
        },
        "raw_text": {"type": "string", "description": "The receipt text, as read"},
        "confidence": {"type": "number", "description": "0-1: how sure you are of vendor, date and amounts"},
    },
    "required": ["vendor", "date", "receipt_total", "line_items", "confidence"],
}

LOG_CLASSIFICATION = os.getenv("LOG_CLASSIFICATION", "false").lower() == "true"


def make_provider(spec: dict):
    kind = spec.get("kind")
    if kind == "anthropic":
        if not spec.get("api_key"):
            raise ProviderError("no_key")
        # Here, not above: the SDK is most of the worker's start-up time and
        # memory, and only this provider needs it.
        from worker.anthropic_provider import AnthropicProvider

        return AnthropicProvider(spec["api_key"], spec.get("base_url") or None)
    if kind == "openai_compatible":
        if not spec.get("base_url"):
            raise ProviderError("no_base_url")
        return OpenAICompatibleProvider(spec["base_url"], spec.get("api_key") or None)
    if kind == "model_hub":
        if not spec.get("base_url"):
            raise ProviderError("no_base_url")
        if not spec.get("api_key"):
            raise ProviderError("no_key")
        return ModelHubProvider(spec["base_url"], spec["api_key"], priority=spec.get("priority") or "bulk")
    if kind == "tesseract":
        return TesseractProvider()
    raise ProviderError("unknown_provider")


async def read(spec: dict, data: bytes, *, provider=None) -> dict:
    """Read one receipt with the provider in spec. Returns the summary the API
    stores, plus usage and the model that actually answered."""
    # Whatever takes a while without waiting (loading the SDK, decoding a photo)
    # runs in a thread, so the worker keeps answering.
    provider = provider or await asyncio.to_thread(make_provider, spec)
    if provider.kind == "tesseract":
        result = await provider.extract_raw(data)
    else:
        content, media_type = await asyncio.to_thread(
            images.prepare, data, pdf_ok=getattr(provider, "reads_pdf", False)
        )
        request = VisionRequest(
            system=SYSTEM,
            image=content,
            media_type=media_type,
            prompt=PROMPT,
            tool_name="record_receipt",
            tool_description="Record the receipt's vendor, date, totals and classified line items.",
            schema=SCHEMA,
            max_tokens=int(spec.get("max_tokens") or 4096),
            effort=spec.get("effort") or None,
            fallback=spec.get("fallback") or None,
        )
        result = await provider.extract(spec["model"], request)
    if result.data is None:
        # The model answered in prose: usually "this isn't a receipt".
        raise ProviderError("no_reading", (result.text or "")[:200])
    summary = summarize_qualification(dict(result.data))
    if LOG_CLASSIFICATION:
        log_classification(summary)
    return {
        "result": {
            "vendor": str(summary.get("vendor") or "")[:200],
            "date": str(summary.get("date") or ""),
            "amount": summary["amount"],
            "hsa_status": summary["hsa_status"],
            "hsa_qualified": summary["hsa_qualified"],
            "receipt_total": summary.get("receipt_total"),
            "sales_tax": summary.get("sales_tax"),
            "line_items": [i for i in summary.get("line_items") or [] if isinstance(i, dict)],
            "raw_text": str(summary.get("raw_text") or "")[:20000],
            "confidence": summary.get("confidence"),
        },
        "usage": {"input_tokens": result.usage.input_tokens, "output_tokens": result.usage.output_tokens},
        "model": result.model or spec.get("model") or provider.kind,
        "prompt_version": PROMPT_VERSION,
    }


async def test(spec: dict) -> None:
    await (await asyncio.to_thread(make_provider, spec)).test(spec.get("model") or "")
