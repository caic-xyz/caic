# Model Prices and Usage

## New models

When a provider offers a new model:

1. Add its price to [pricing.json](pricing.json) with its `source` and `retrieved` date. Without its own entry, a
   model takes the price of the longest ID that its own extends, such as `claude-opus-5` for `claude-opus-5-6`.
2. Move the fake agent to it in the same change, so that the website captures show current models and context windows:
   - `VisualModelInventory` in [agent.go](../smoketest/agent.go)
   - The subagent models and `CONTEXT_WINDOW` in [fake_agent.py](../smoketest/fake_agent.py)
   - The tasks in `e2e/tests/gen-screenshots.spec.ts` and `e2e/tests/prompt-input.spec.ts`, and the usage in
     `e2e/visual-fixtures.ts`
3. Run `make screenshots-update`.
