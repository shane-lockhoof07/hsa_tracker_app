#!/usr/bin/env python3
"""Check Claude's HSA classification against receipts with known answers.

The unit tests in test_qualification.py cover the arithmetic once items are
classified. This covers the part they can't: whether the prompt actually gets
the classification right. It makes real API calls, so it costs money (cents)
and is not part of any automated run.

    export ANTHROPIC_API_KEY=sk-ant-...   # MODEL defaults to claude-sonnet-5-5
    python3 check_classification.py path/to/receipt.jpg --expect 34.50
    python3 check_classification.py path/to/receipt.jpg      # just show the split

Run it whenever the prompt or model changes, on a handful of receipts you have
already worked out by hand. Disagreements are the signal -- a receipt where the
model and your own reading differ is worth adding to the prompt's rules.
"""

import argparse
import asyncio
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))


MIME_BY_SUFFIX = {
    ".jpg": "image/jpeg",
    ".jpeg": "image/jpeg",
    ".png": "image/png",
    ".gif": "image/gif",
    ".webp": "image/webp",
}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("image", help="Receipt image to classify")
    parser.add_argument(
        "--expect",
        type=float,
        help="Qualified amount you worked out by hand; exits non-zero on mismatch",
    )
    parser.add_argument("--json", action="store_true", help="Dump the raw parsed response")
    args = parser.parse_args()

    if not os.getenv("ANTHROPIC_API_KEY"):
        sys.exit("ANTHROPIC_API_KEY is not set.")

    suffix = os.path.splitext(args.image)[1].lower()
    mime = MIME_BY_SUFFIX.get(suffix)
    if mime is None:
        sys.exit(f"Unsupported image type {suffix!r}. Use {', '.join(MIME_BY_SUFFIX)}.")

    # Imported here so --help works without the OCR stack installed.
    from worker.receipt import read

    with open(args.image, "rb") as fh:
        image_data = fh.read()

    spec = {"kind": "anthropic", "api_key": os.environ["ANTHROPIC_API_KEY"],
            "model": os.getenv("MODEL", "claude-sonnet-5-5"), "effort": os.getenv("EFFORT", "high")}
    result = asyncio.run(read(spec, image_data))["result"]

    if args.json:
        print(json.dumps(result, indent=2))
        return

    print(f"{result.get('vendor', '?')}  {result.get('date', '?')}")
    print(f"receipt total: ${result.get('receipt_total', 0):.2f}")
    print()

    for line in result.get("line_items") or []:
        mark = "OK " if line.get("hsa_qualified") else "  -"
        print(
            f"  {mark} ${_to_float(line.get('amount')):>7.2f}  "
            f"{line.get('description', '?')}"
        )
        reason = line.get("reason")
        if reason:
            print(f"          {reason}")

    print()
    print(f"  qualified items: ${result.get('qualified_subtotal', 0):.2f}")
    print(f"      excluded:    ${result.get('unqualified_subtotal', 0):.2f}")
    print(f"      tax claimed: ${result.get('qualified_tax', 0):.2f}")
    print(f"  -> {result.get('hsa_status')}, claiming ${result.get('amount', 0):.2f}")

    if args.expect is not None:
        actual = _to_float(result.get("amount"))
        if abs(actual - args.expect) < 0.01:
            print(f"\nMatches expected ${args.expect:.2f}")
        else:
            print(f"\nMISMATCH: expected ${args.expect:.2f}, got ${actual:.2f}")
            sys.exit(1)


def _to_float(value, default=0.0):
    try:
        return float(value)
    except (TypeError, ValueError):
        return default


if __name__ == "__main__":
    main()
