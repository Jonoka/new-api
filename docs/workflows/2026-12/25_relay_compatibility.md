# Relay compatibility checks

Apply GPT-6 Chat sampling and token rules to the mapped model after resolving
reasoning effort. Keep the original model for routing and pricing and preserve
raw request forwarding.

Keep custom tool definitions, grammar, choices, call IDs, free-form input and
results intact when converting between Chat and Responses for Codex. Exercise
mixed function/custom calls and streaming with synthetic requests. Reject native
Gemini `:countTokens` before generation and reservation. Verify adjacent
generation routes independently.

Use hosted Actions for Go tests, race checks, frontend builds and the amd64
image rehearsal. Compare the existing accounting schema on both candidate
starts and compare the drained financial snapshot after rollback to the
pinned previous image. No database or model price migration is required.

## Contracts and upstream references

- QuantumNous/new-api #7211, #7559, #8064, #8375 and #8613 cover mapped
  Chat requests, including dated snapshots. GPT-6 Sol and Luna retain sampling
  by default or at `none`. GPT-6.1 Terra requires explicit `none`. GPT-6 Astra,
  6.1 Sol, 6.2 Astra/Sol and 6.3 Astra always drop temperature, top-p and both
  log probability fields. Explicit `max_completion_tokens` takes precedence.
- #8520, dcd91be6 and #8804 cover nested and flat custom tools, grammar,
  correlated results and recovery of omitted completed output. Use the existing
  Chat-to-Responses policy and Responses-to-Chat channel setting. The native
  Codex route keeps its Responses payload. No routing policy is enabled here.
- #7388 covers native Gemini POST actions. This fork also registers the
  `/v1/models/` alias alongside `/v1beta/models/`. Both reject `:countTokens`
  before authorization, distribution or quota reservation.
- The hosted workflow runs focused Go tests, then exercises a synthetic
  wallet and mock HTTP gateways in the candidate image. Check the run for
  zero calls and an identical ledger on rejected requests, three ordinary
  relay charges and the final drained rollback digest.
