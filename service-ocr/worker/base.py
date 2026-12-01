"""The provider interface: one structured-output call on an image or PDF.

Ported from tbr-app (app/services/ai/base.py)."""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import Any, Protocol


@dataclass
class VisionRequest:
    system: str
    image: bytes
    # image/jpeg, image/png, image/webp, or application/pdf (Anthropic only).
    media_type: str
    prompt: str
    # Name, description and JSON Schema of the single tool the model fills in.
    tool_name: str
    tool_description: str
    schema: dict[str, Any]
    max_tokens: int = 2048
    effort: str | None = None
    # "default" | "off" | a model id. Only providers that support refusal
    # fallbacks look at it.
    fallback: str | None = None


@dataclass
class Usage:
    input_tokens: int = 0
    output_tokens: int = 0


@dataclass
class VisionResult:
    # None when the model answered in prose instead of filling in the schema
    # (usually: it saw nothing to extract and said so). `text` holds the prose.
    data: dict[str, Any] | None
    usage: Usage = field(default_factory=Usage)
    model: str = ""
    text: str = ""


class ProviderError(RuntimeError):
    """A call failed. `error_class` is a short, log-safe category."""

    def __init__(self, error_class: str, message: str = ""):
        super().__init__(message or error_class)
        self.error_class = error_class


class Refused(ProviderError):
    def __init__(self, message: str = "the model declined to process this image"):
        super().__init__("refused", message)


class VisionProvider(Protocol):
    kind: str

    async def extract(self, model: str, request: VisionRequest) -> VisionResult: ...

    async def test(self, model: str) -> None:
        """A minimal real call. Raises ProviderError if it fails."""
