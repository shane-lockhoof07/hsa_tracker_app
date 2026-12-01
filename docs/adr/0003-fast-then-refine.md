# 0003: Fast at upload, checked overnight, people have the last word

**Status:** accepted, 2026-11

## Context
A receipt should be usable seconds after upload, but eligibility is a
judgement call per line, and the stronger models that make it more reliably
are slower and cost more. Eventually the overnight pass should run on a local
GPU that is free only at night.

## Decision
Each AI route has a fast and a strong tier and a policy. The fast tier answers
at upload. A persistent job re-reads the receipt with the strong tier in a
configurable overnight window (or at a deadline) and reconciles. Every reading
is kept.

The overnight pass **never changes a receipt a person has confirmed or
edited**; it attaches a suggestion. Marking a receipt used counts as a person
acting on it.

## Consequences
- Immediate and cheap, more reliable by morning.
- Two readings of every receipt plus people's verdicts accumulate as a
  labelled dataset: what's needed to evaluate a small local model against the
  big ones, or to fine-tune one.
- More states to explain; the review panel shows the image and both readings so
  a flag is never a mystery.
