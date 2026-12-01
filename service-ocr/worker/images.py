"""Turning an uploaded receipt into something a model can read, safely.

Uploads are untrusted. Pillow's decompression-bomb guard is set explicitly,
the decoded size is bounded before anything is resized, and only real image
or PDF content gets through (the bytes are checked, not the file name).
"""

from __future__ import annotations

import io

import pillow_heif
from PIL import Image, ImageOps

pillow_heif.register_heif_opener()

MAX_BYTES = 20 * 1024 * 1024
MAX_PIXELS = 50_000_000
# Vision models downscale anything bigger anyway; 2048 keeps receipt text
# legible at well under 1 MB.
MAX_EDGE = 2048
PDF_MAX_PAGES = 10

Image.MAX_IMAGE_PIXELS = MAX_PIXELS


class BadUpload(ValueError):
    """The file is not a readable receipt image or PDF."""


def is_pdf(data: bytes) -> bool:
    return data[:5] == b"%PDF-"


def _to_jpeg(image: Image.Image) -> bytes:
    # Re-encoding drops the EXIF orientation tag, so bake the rotation in.
    image = ImageOps.exif_transpose(image).convert("RGB")
    image.thumbnail((MAX_EDGE, MAX_EDGE))
    buf = io.BytesIO()
    image.save(buf, format="JPEG", quality=85)
    return buf.getvalue()


def _open_image(data: bytes) -> Image.Image:
    try:
        image = Image.open(io.BytesIO(data))
        if image.width * image.height > MAX_PIXELS:
            raise BadUpload("the image is too large")
        image.load()
        return image
    except BadUpload:
        raise
    except (Image.DecompressionBombError, Image.DecompressionBombWarning) as exc:
        raise BadUpload("the image is too large") from exc
    except Exception as exc:  # noqa: BLE001 - any decoder failure means "not an image"
        raise BadUpload("the file is not a readable image") from exc


def _pdf_first_page(data: bytes) -> bytes:
    from pdf2image import convert_from_bytes  # poppler; only needed for this path

    try:
        pages = convert_from_bytes(data, dpi=150, first_page=1, last_page=1, size=(None, MAX_EDGE))
    except Exception as exc:  # noqa: BLE001
        raise BadUpload("the PDF could not be read") from exc
    if not pages:
        raise BadUpload("the PDF has no pages")
    return _to_jpeg(pages[0])


def prepare(data: bytes, *, pdf_ok: bool) -> tuple[bytes, str]:
    """Return (bytes, media type) ready for a provider.

    pdf_ok: the provider reads PDFs natively (Claude reads every page, which
    matters for an EOB whose total is on page 2). Otherwise the first page is
    rendered to an image.
    """
    if not data:
        raise BadUpload("the file is empty")
    if len(data) > MAX_BYTES:
        raise BadUpload("the file is too large")
    if is_pdf(data):
        if pdf_ok:
            return data, "application/pdf"
        return _pdf_first_page(data), "image/jpeg"
    return _to_jpeg(_open_image(data)), "image/jpeg"


def as_image(data: bytes) -> Image.Image:
    """An RGB image of the receipt (first page of a PDF), for local OCR."""
    if is_pdf(data):
        return Image.open(io.BytesIO(_pdf_first_page(data)))
    return ImageOps.exif_transpose(_open_image(data)).convert("RGB")
