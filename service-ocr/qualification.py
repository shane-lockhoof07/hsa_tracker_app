"""Collapsing Claude's per-line-item classification into a single receipt row.

Kept separate from main.py so it can be tested without importing the OCR stack
(pytesseract, pdf2image, pillow_heif), none of which is needed to decide how
much of a receipt is HSA-qualified.
"""


def _to_float(value, default=0.0):
    """Coerce a model-supplied number, tolerating strings and nulls."""
    try:
        return float(value)
    except (TypeError, ValueError):
        return default


def summarize_qualification(parsed: dict) -> dict:
    """Collapse per-item classification into the fields the API stores.

    The receipt row holds a single amount, and for a partially-qualified receipt
    that amount is the qualified portion only (see migration 003) -- so the
    qualified line items are summed here rather than the receipt total being
    passed through. Sales tax on qualified items is itself qualified, and is
    apportioned by the qualified share of the pre-tax subtotal.
    """
    line_items = parsed.get("line_items") or []

    qualified_subtotal = 0.0
    unqualified_subtotal = 0.0
    for item in line_items:
        if not isinstance(item, dict):
            continue
        amount = _to_float(item.get("amount"))
        if item.get("hsa_qualified"):
            qualified_subtotal += amount
        else:
            unqualified_subtotal += amount

    subtotal = qualified_subtotal + unqualified_subtotal
    sales_tax = _to_float(parsed.get("sales_tax"))

    # Apportion tax by the qualified share. Receipts rarely break tax out per
    # item, and charging all of it to either side is wrong whenever the basket
    # is mixed.
    qualified_tax = 0.0
    if sales_tax > 0 and subtotal > 0:
        qualified_tax = sales_tax * (qualified_subtotal / subtotal)

    qualified_amount = round(qualified_subtotal + qualified_tax, 2)

    if not line_items:
        # No itemization came back -- fall back to the receipt total and let the
        # user classify. Better than reporting $0 on a real receipt.
        qualified_amount = round(_to_float(parsed.get("receipt_total")), 2)
        status = "Yes" if qualified_amount > 0 else "No"
    elif unqualified_subtotal == 0 and qualified_subtotal > 0:
        status = "Yes"
    elif qualified_subtotal == 0:
        status = "No"
    else:
        status = "Partially"

    parsed["amount"] = qualified_amount
    parsed["hsa_status"] = status
    parsed["hsa_qualified"] = status != "No"
    parsed["qualified_subtotal"] = round(qualified_subtotal, 2)
    parsed["unqualified_subtotal"] = round(unqualified_subtotal, 2)
    parsed["qualified_tax"] = round(qualified_tax, 2)
    parsed["items"] = [
        item.get("description", "")
        for item in line_items
        if isinstance(item, dict) and item.get("description")
    ]
    return parsed


def log_classification(summary: dict) -> None:
    """Print the per-item verdicts so a wrong total can be traced to an item.

    The reason each item was kept or dropped is the only place the model's
    judgment is visible -- it is not stored on the receipt or shown in the UI,
    so without this a surprising total gives you nothing to go on.
    """
    print(
        f"HSA classification: {summary.get('vendor', '?')} "
        f"{summary.get('date', '?')} -> {summary.get('hsa_status')} "
        f"${summary.get('amount', 0):.2f} "
        f"(items ${summary.get('qualified_subtotal', 0):.2f} "
        f"+ tax ${summary.get('qualified_tax', 0):.2f}, "
        f"excluded ${summary.get('unqualified_subtotal', 0):.2f})"
    )
    for line in summary.get("line_items") or []:
        if not isinstance(line, dict):
            continue
        mark = "keep" if line.get("hsa_qualified") else "drop"
        print(
            f"  {mark} ${_to_float(line.get('amount')):>7.2f}  "
            f"{line.get('description', '?')}"
            + (f"  -- {line['reason']}" if line.get("reason") else "")
        )
