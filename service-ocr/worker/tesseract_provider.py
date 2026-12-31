"""Basic local OCR with Tesseract: no key, no network, low accuracy.

It reads text, not meaning, so it can't classify line items. It reports the
total it finds and leaves the classification to a person (or the overnight
pass with a real model).
"""

from __future__ import annotations

import asyncio
import re

from worker.base import Usage, VisionResult
from worker import images

KNOWN_VENDORS = r"(Walgreens|CVS|Costco|Walmart|Target|Kroger|Safeway|Rite Aid|King Soopers)"


def parse_text(text: str) -> dict:
    vendor = re.search(KNOWN_VENDORS, text, re.I)
    # The largest money amount on a receipt is almost always the total.
    amounts = [float(a.replace(",", "")) for a in re.findall(r"\$?\s*(\d{1,6}(?:,\d{3})*\.\d{2})\b", text)]
    date = re.search(r"\b(\d{1,2})[-/](\d{1,2})[-/](\d{2,4})\b", text)
    parsed_date = ""
    if date:
        month, day, year = date.groups()
        if len(year) == 2:
            year = "20" + year
        parsed_date = f"{month.zfill(2)}/{day.zfill(2)}/{year}"
    return {
        "vendor": vendor.group(1) if vendor else "Unknown",
        "date": parsed_date,
        "receipt_total": max(amounts) if amounts else 0.0,
        "line_items": [],
        "raw_text": text,
        "confidence": 0.3,
    }


class TesseractProvider:
    kind = "tesseract"
    reads_pdf = False

    async def extract_raw(self, data: bytes) -> VisionResult:
        import pytesseract

        text = await asyncio.to_thread(lambda: pytesseract.image_to_string(images.as_image(data)))
        return VisionResult(data=parse_text(text), usage=Usage(), model="tesseract")

    async def test(self, model: str) -> None:
        import pytesseract

        pytesseract.get_tesseract_version()
