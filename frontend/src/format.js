// Small display helpers shared by the views.

const money = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD" });

export function dollars(v) {
  return money.format(Number(v) || 0);
}

export function statusColor(s) {
  return { Yes: "green", Partially: "orange", No: "grey" }[s] || "grey";
}

const REASONS = {
  low_confidence: "The model wasn't sure about this one",
  refined: "The overnight model read it differently and corrected it",
  suggestion: "The overnight model suggests a change",
};

export function reviewLabel(r) {
  return REASONS[r.review_reason] || "Needs a look";
}
