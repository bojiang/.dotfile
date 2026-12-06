# Goal: Verify NLTest Programmatic Scheduling at Concurrency 3

Reproducibly measure and verify `nl-test` programmatic scheduling using real `pi` (`deepseek/deepseek-flash`) agents under:
1. `single-large`: single large multi-package rule alone at `--concurrency 3 --context-window 25000` (proving spare-slot parallelization, live English steers on every same-test assignment, and deterministic aggregation).
2. `multiple-small`: multiple independent small rules at `--concurrency 3 --context-window 25000` (proving global cap 3 and cross-test fairness).
