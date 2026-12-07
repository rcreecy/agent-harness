# Escape and regression ledger

No implementation or executed tests yet; no escaped defects are established. This is an empty baseline, not a claim that the future implementation is defect-free.

Record an escape when a defect passes an earlier accepted gate, or a required gate is later shown to have been invalidly satisfied. Use a stable finding ID and preserve earlier receipts. Avoid duplicating ordinary unaccepted implementation findings in this ledger.

| ID | First observed | Affected revision / accepted gate | Expected vs actual / impact | Root cause and evidence | Minimal corrective action / regression | Verification revision and result | Status |
|---|---|---|---|---|---|---|---|

Status: `OPEN`, `FIX_READY`, `VERIFIED`, `CLOSED`, `REJECTED`, `SUPERSEDED`. CI success or reported fix alone does not close an escape. Review exact revision and original failure; verify independently where required. A blocking escape requires safe remediation or explicit authorized disposition. Nonblocking improvement opportunities are not escapes simply because a preferable implementation exists. Track recurrence patterns and revise a gate only when evidence supports it.
