"""Tests for collapsing line-item classification into a receipt row.

Run with `python3 -m unittest discover service-ocr` (or pytest, which picks
these up too). No API key or network needed -- these cover the arithmetic and
the status decision, not whether Claude classifies a given item correctly.
"""

import unittest

from qualification import summarize_qualification


def item(description, amount, qualified):
    return {
        "description": description,
        "amount": amount,
        "hsa_qualified": qualified,
    }


class TestPartialQualification(unittest.TestCase):
    def test_mixed_basket_sums_only_qualified_items(self):
        """The headline case: a pharmacy run with medical and grocery items."""
        result = summarize_qualification(
            {
                "receipt_total": 47.28,
                "sales_tax": 0.0,
                "line_items": [
                    item("Ibuprofen 200ct", 12.99, True),
                    item("Band-Aids", 4.49, True),
                    item("Paper towels", 8.99, False),
                    item("Potato chips", 3.79, False),
                    item("Thermometer", 17.02, True),
                ],
            }
        )
        self.assertEqual(result["hsa_status"], "Partially")
        self.assertEqual(result["amount"], 34.50)
        self.assertEqual(result["unqualified_subtotal"], 12.78)
        self.assertTrue(result["hsa_qualified"])

    def test_all_qualified_is_yes(self):
        result = summarize_qualification(
            {
                "receipt_total": 30.00,
                "line_items": [
                    item("Prescription", 20.00, True),
                    item("Gauze pads", 10.00, True),
                ],
            }
        )
        self.assertEqual(result["hsa_status"], "Yes")
        self.assertEqual(result["amount"], 30.00)

    def test_nothing_qualified_is_no(self):
        """A pure grocery run should claim nothing, not the total."""
        result = summarize_qualification(
            {
                "receipt_total": 25.00,
                "line_items": [
                    item("Milk", 4.00, False),
                    item("Bread", 3.00, False),
                    item("Shampoo", 18.00, False),
                ],
            }
        )
        self.assertEqual(result["hsa_status"], "No")
        self.assertEqual(result["amount"], 0.0)
        self.assertFalse(result["hsa_qualified"])


class TestSalesTax(unittest.TestCase):
    def test_tax_apportioned_by_qualified_share(self):
        """Tax on qualified items is itself qualified, so it is split, not dropped.

        60/40 split of a $50 subtotal with $5.00 tax -> $3.00 of tax qualifies.
        """
        result = summarize_qualification(
            {
                "receipt_total": 55.00,
                "sales_tax": 5.00,
                "line_items": [
                    item("Allergy medicine", 30.00, True),
                    item("Snacks", 20.00, False),
                ],
            }
        )
        self.assertEqual(result["qualified_tax"], 3.00)
        self.assertEqual(result["amount"], 33.00)
        self.assertEqual(result["hsa_status"], "Partially")

    def test_all_tax_qualifies_when_basket_fully_qualified(self):
        result = summarize_qualification(
            {
                "receipt_total": 21.50,
                "sales_tax": 1.50,
                "line_items": [item("Bandages", 20.00, True)],
            }
        )
        self.assertEqual(result["amount"], 21.50)
        self.assertEqual(result["hsa_status"], "Yes")

    def test_no_tax_qualifies_when_nothing_qualifies(self):
        result = summarize_qualification(
            {
                "receipt_total": 21.50,
                "sales_tax": 1.50,
                "line_items": [item("Candy", 20.00, False)],
            }
        )
        self.assertEqual(result["qualified_tax"], 0.0)
        self.assertEqual(result["amount"], 0.0)

    def test_missing_tax_field_is_fine(self):
        result = summarize_qualification(
            {"receipt_total": 10.00, "line_items": [item("Aspirin", 10.00, True)]}
        )
        self.assertEqual(result["qualified_tax"], 0.0)
        self.assertEqual(result["amount"], 10.00)


class TestMalformedModelOutput(unittest.TestCase):
    """Claude can return odd shapes; none of them should raise or overclaim."""

    def test_no_line_items_falls_back_to_receipt_total(self):
        """Better to claim the total and let the user correct than report $0."""
        result = summarize_qualification({"receipt_total": 42.00, "line_items": []})
        self.assertEqual(result["amount"], 42.00)
        self.assertEqual(result["hsa_status"], "Yes")

    def test_string_amounts_are_coerced(self):
        result = summarize_qualification(
            {
                "receipt_total": "15.00",
                "sales_tax": "1.00",
                "line_items": [
                    {"description": "Cough syrup", "amount": "9.00", "hsa_qualified": True},
                    {"description": "Soda", "amount": "5.00", "hsa_qualified": False},
                ],
            }
        )
        self.assertEqual(result["qualified_subtotal"], 9.00)
        self.assertEqual(result["hsa_status"], "Partially")

    def test_unparseable_amount_is_skipped_not_claimed(self):
        result = summarize_qualification(
            {
                "receipt_total": 20.00,
                "line_items": [
                    {"description": "Mystery", "amount": None, "hsa_qualified": True},
                    item("Ibuprofen", 12.00, True),
                ],
            }
        )
        self.assertEqual(result["qualified_subtotal"], 12.00)

    def test_missing_qualified_flag_defaults_to_unqualified(self):
        """An item the model didn't classify must not be claimed."""
        result = summarize_qualification(
            {
                "receipt_total": 20.00,
                "line_items": [
                    {"description": "Unlabeled item", "amount": 20.00},
                ],
            }
        )
        self.assertEqual(result["hsa_status"], "No")
        self.assertEqual(result["amount"], 0.0)

    def test_zero_dollar_receipt_is_no_not_yes(self):
        result = summarize_qualification({"receipt_total": 0, "line_items": []})
        self.assertEqual(result["hsa_status"], "No")
        self.assertFalse(result["hsa_qualified"])


class TestStoredFields(unittest.TestCase):
    def test_items_list_is_flattened_for_display(self):
        result = summarize_qualification(
            {
                "receipt_total": 10.00,
                "line_items": [item("Aspirin", 6.00, True), item("Gum", 4.00, False)],
            }
        )
        self.assertEqual(result["items"], ["Aspirin", "Gum"])

    def test_rounding_avoids_floating_point_cents(self):
        """0.1 + 0.2 style drift must not reach the stored amount."""
        result = summarize_qualification(
            {
                "receipt_total": 0.30,
                "line_items": [item("A", 0.10, True), item("B", 0.20, True)],
            }
        )
        self.assertEqual(result["amount"], 0.30)


if __name__ == "__main__":
    unittest.main()
