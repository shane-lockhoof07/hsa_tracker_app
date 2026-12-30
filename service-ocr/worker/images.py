"""Turning an uploaded receipt into something a model can read, safely.

Uploads are untrusted. Pillow's decompression-bomb guard is set explicitly,
the decoded size is bounded before anything is resized, and only real image
or PDF content gets through (the bytes are checked, not the file name).
"""

from __future__ import annotations

import io
import threading

import pillow_heif
from PIL import Image, ImageOps

pillow_heif.register_heif_opener()

MAX_BYTES = 20 * 1024 * 1024
MAX_PIXELS = 50_000_000
# Vision models downscale anything bigger anyway; 2048 keeps receipt text
# legible at well under 1 MB.
MAX_EDGE = 2048
PDF_MAX_PAGES = 10
# What the app shows beside a receipt's values: readable, a tenth of a photo.
PREVIEW_EDGE = 1600
PDF_SECONDS = 60

Image.MAX_IMAGE_PIXELS = MAX_PIXELS

# One picture at a time: a decoded 50-megapixel photo is 200 MB, and the worker
# has 768 MB and one CPU.
_decoding = threading.Lock()


class BadUpload(ValueError):
    """The file is not a readable receipt image or PDF."""


def is_pdf(data: bytes) -> bool:
    return data[:5] == b"%PDF-"


def _to_jpeg(image: Image.Image, edge: int = MAX_EDGE) -> bytes:
    # Shrink first: turning and converting each copy the whole picture. Only
    # for plain color or grey, though; a palette has to be converted before it
    # can be resized well.
    if image.mode in ("RGB", "L"):
        image.thumbnail((edge, edge))
    # Re-encoding drops the EXIF orientation tag, so bake the rotation in.
    image = ImageOps.exif_transpose(image).convert("RGB")
    image.thumbnail((edge, edge))
    buf = io.BytesIO()
    image.save(buf, format="JPEG", quality=85)
    return buf.getvalue()


def _open_image(data: bytes, edge: int | None = None) -> Image.Image:
    """edge: the size it will be shrunk to. A JPEG at least twice that is then
    decoded at a half, a quarter or an eighth, never below edge."""
    try:
        image = Image.open(io.BytesIO(data))
        if image.width * image.height > MAX_PIXELS:
            raise BadUpload("the image is too large")
        if edge and image.format in ("JPEG", "MPO"):
            image.draft("RGB", (edge, edge))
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
        pages = convert_from_bytes(data, dpi=150, first_page=1, last_page=1, size=(None, MAX_EDGE), timeout=PDF_SECONDS)
    except Exception as exc:  # noqa: BLE001
        raise BadUpload("the PDF could not be read") from exc
    if not pages:
        raise BadUpload("the PDF has no pages")
    return _to_jpeg(pages[0])


def preview(data: bytes) -> bytes:
    """A small JPEG of a receipt photo, to show in the app."""
    if len(data) > MAX_BYTES:
        raise BadUpload("the file is too large")
    with _decoding:
        return _to_jpeg(_open_image(data, PREVIEW_EDGE), PREVIEW_EDGE)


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
        with _decoding:
            return _pdf_first_page(data), "image/jpeg"
    with _decoding:
        return _to_jpeg(_open_image(data, MAX_EDGE)), "image/jpeg"


def as_image(data: bytes) -> Image.Image:
    """An RGB image of the receipt (first page of a PDF), for local OCR."""
    with _decoding:
        if is_pdf(data):
            return Image.open(io.BytesIO(_pdf_first_page(data)))
        return ImageOps.exif_transpose(_open_image(data)).convert("RGB")
