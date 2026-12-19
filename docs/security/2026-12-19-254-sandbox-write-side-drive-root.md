# Security audit: #254 Windows write-side drive-root closure

- Issue: #254 (follow-up F2 from the #183 audit)
- Branch: `ai/opencode/254-sandbox-write-side-drive-root` (off main `905e896`)
- Commits: `5b91db4` (fail closed on absent drive-rooted write targets), `0f8fd18` (cover `>|` and cmd wrappers in write-target classification), `595f411` (keep cmd prefix open across switches before `/c` or `/k`)
- Date: 2026-12-19, L1 re-check 2026-12-20
- Lane: Full (trust-boundary change; exploit-path review required)
- Scope: `internal/sandbox/systemexec.go`, `internal/sandbox/systemexec_helpers_table_test.go`, `internal/sandbox/systemexec_windows_slash_test.go`. Test files are purely additive; no other production package changed.

## Method

1. Staged scanner: `/home/amurru/.config/opencode/scripts/security-scan.sh --target . --lane full`, artifacts in `.security-reports/`.
2. Manual data-flow trace of every token form reaching the Windows write-side probe: shell-form token stream, explicit argv, `env -S` splices, attached/leading/detached redirects, `md`/`mkdir` operands, cmd wrapper grammar.
3. Exploit-path review of the changed trust boundary: map the write spellings, try to construct a minimal legitimate sequence with an illegitimate outcome (create a drive-root file), and attempt to disprove each candidate against the code.

Execution-gate note: `go test` and `go vet` were not permitted in the auditor session's shell allowlist, so the suite was not executed from this session. The reviewer verdict (approve, two rounds) and the `windows-latest` CI job (`.github/workflows/test.yml`) are the execution proof. Every cmd.exe child-side claim is marked "needs manual verification" for a real Windows host; the audit-side verdicts are code-verified.

## Staged scanner - triaged, no verified findings in the diff

- gitleaks (13): 9 in test fixtures (`internal/agent/audit_chain_test.go`, discord/telegram flow tests), 4 in `internal/util/redact.go` (the redaction regexes themselves). All pre-existing, none in the diff.
- semgrep (14): urllib audits in `.agents/skills/` scripts, `internal/mcp/install.go:174` (bounded via `io.LimitReader` - mitigated), `internal/sandbox/procattr_windows.go:57-58` (standard `unsafe` CreateProcess pattern, file not touched by this diff). All pre-existing, none in `systemexec.go` or the changed tests.
- osv-scanner: 0 findings (96 Go + 367 pnpm packages).
- trivy-config (1): Dockerfile HEALTHCHECK (LOW), pre-existing.
- trivy-fs: FAILED (vulnerability DB download, disk quota in the scanner environment) - not a finding; dependency CVE coverage fell back to osv-scanner (clean).

## Findings

### L1 - Low - CLOSED by `595f411` - cmd prefix grammar dropped on valid switches other than `/d`

- Location (pre-fix): `internal/sandbox/systemexec.go` `auditWriteState.word` cmd-prefix branch (now `:4714-4731`).
- Class: audit/execute divergence, write classification lost. Boundary: attacker-controlled command line -> audit verdict -> cmd.exe child FS write.
- Evidence: before `595f411` the prefix branch accepted only `/d` before `/c|/k`; any other switch (`/s`, `/q`, `/a`, `/u`, `/e:on`, `/f:on`, `/v:on`) cleared `cmdPrefix`, so a real payload was never classified. cmd documents `[[/S] [/C | /K]]` plus those switches before the payload.
- Exploit path: `cmd /d /s /c md /note` (the `/d /s /c` spelling common runtimes use) or `cmd /q /c md /note`, with `C:\note` absent: no write flag, the probe allows the absent candidate, and the child `md` creates `C:\note`. Same for explicit argv `cmd ["/d","/s","/c","md","/note"]`.
- Remediation: applied in `595f411` (keep the prefix open across any `/...` switch word until `/c` or `/k`).
- Verification: code-verified; the new Windows deny tests pin the shell-form and explicit-argv cases. End-to-end cmd behavior needs a real Windows host.

### M1 - Low - needs manual verification: caret escapes are not modeled

- Location: `systemexec.go:4498-4500` (`unescapeAuditToken` passes Windows tokens verbatim), `:4566-4598` (splitter treats no escape on Windows).
- cmd.exe strips `^` before resolving command names and redirect targets. `echo x > ^/note`, `md ^/note` and `m^d /note` therefore reach `/note` or `md` at the drive root while the audit sees a non-switch-shaped token (the probe never runs) or a non-`md` command word.
- Audit side code-verified; the cmd side needs a Windows host. Pre-existing, same class as F2, not in the documented residual list.
- Remediation: strip unquoted `^` runs (fail closed on ambiguity) before classification, or record explicitly as a residual. Recommend filing as its own issue.

### M2 - Low - needs manual verification: attached command/switch spellings

- Location: `systemexec.go:4650-4658` (`auditCommandBase`); cmd-prefix branch `:4714-4731`.
- `cmd/c md /note` and `md/note` read as `c` / `note`. If cmd parses them as `cmd /c` and `md /note` (as it does for forms like `dir/s`), both bypass classification. Needs a Windows host to confirm.
- Remediation: confirm on a Windows host, then classify attached `/c`/`/k` and `md`/`mkdir` operands or record as a residual. Recommend filing as its own issue.

### A1 - Low (availability, intended) - quoted prose redirect now denies

- Location: `systemexec.go:4936-4946`; pinned by `systemexec_windows_slash_test.go` "prose redirect write target denies" (`echo "x > /note"`).
- cmd.exe does not redirect inside quotes, so this is a false positive; it is the documented trade-off (blueprint open question 1) and deny-only. `echo "x > /tmp"` denies on a host without `C:\tmp`. Acceptable for this lane; a quote-aware refinement belongs with the #255 prose work.

### O1 - Informational - `>|` strip is shared, so Unix verdicts also tighten

- Location: `systemexec.go:4221-4227`.
- On main, `echo x >|/etc/passwd` stripped to `|/etc/passwd`, took the relative branch and was ALLOWED on Unix. It now strips to `/etc/passwd` and is confined, closing a real pre-existing Unix write escape. This is a safe-direction deviation from the "Unix bit-identical" guardrail; no existing test pins the old behavior (only the new tables cover `>|`). Recorded, not a finding.

## L1 re-check (`git diff 0f8fd18...595f411`)

- Code: `systemexec.go:4714-4731`. The `/d` one-shot state was removed; any word starting with `/` keeps `cmdPrefix` open, `/c`/`/k` (case-folded) starts the payload, a non-`/` word ends the prefix.
- Spellings checked: `/E:ON`, `/V:ON`, `/F:OFF`, uppercase `/C`, `/Q`, `/A`, `/U`, `/D`, repeated switches, `cmd /c` with no payload (payload set, no further tokens, no classification change), `cmd /k`. All keep or correctly enter the prefix. Quoted `"/c"` is stripped by the tokenizer to `/c` and starts the payload; if cmd does not honor a quoted switch this is over-classification only (deny-only).
- No remaining prefix spelling that clears the state before `/c`/`/k` within cmd's documented `/`-switch grammar. Attached forms remain M2. A non-switch word before `/c` is outside cmd's switch grammar (cmd does not reach a later `/c` as a switch), so it is not a bypass.
- New false classifications: none found. `cmdPrefix` is only set from a command word whose base is `cmd`/`cmd.exe`, so another command's switches cannot enter the state.
- Negative control `dir /d /c md /note` (all unflagged): meaningful as a regression pin, though structurally guaranteed today because only `cmd` sets the prefix. It guards against a future refactor that opens the payload state independently of the command word.
- Verdict: L1 is closed. No new finding from `595f411`.

## Boundary coverage table

| Trust boundary | Verdict |
|---|---|
| Shell token stream -> write-target flags | Reviewed; covered grammar sound; L1 closed; residuals M1, M2, parenthesized groups |
| Attached/leading redirects -> drive-root probe | Reviewed; no path found |
| Detached redirect operator -> next token | Reviewed; no path found |
| md/mkdir operands (direct, `@`, `call`, `start`, `if`, `for`, `cmd /c\|/k` with switches) | Reviewed; no path found beyond residuals |
| Prose (`requireScope=false`) interaction | Reviewed; only adds denials; A1 accepted |
| Deny-only direction / read-absent | Reviewed; verified (write context reaches only the probe; absent read stays allow) |
| Fail-closed discipline (stat error, nil FileInfo, undeterminable drive, canonicalization) | Reviewed; all deny |
| Unix invariance | Reviewed; one deviation O1 (tightening) |
| Explicit argv / `env -S` splice | Reviewed; over-denial only |
| Test seam `windowsDriveRootLstat` | Reviewed; test-only, restored via `t.Cleanup`, no `t.Parallel` |
| Mid-line `cd /d` drive change | Documented residual (same class as #256) |
| Real cmd.exe behavior | Not reviewed (out of scope); needs a Windows host |

## F2 closure status

Closed as reported. Every named F2 spelling (`echo x > /note` and attached/leading variants, `>|`, `>>`, `2>`, `&>`, `md`/`mkdir`, `cmd /C` payload, explicit argv, colon base) now fails closed when the drive-root candidate is absent, and the unsound TOCTOU rationale text is corrected. The write-side class remains partially open through documented residuals: caret escapes (M1), attached command/switch spellings (M2), parenthesized groups, quoted payloads (`cmd /c "md /note"`), `for` variable indirection, other creation utilities, and mid-line drive changes. These are recorded follow-ups, not regressions of the F2 path.

## Follow-ups

- #260: creation utilities beyond `md`/`mkdir` and output redirects (`copy`, `move`, `ren`, `mklink`, `robocopy` output, PowerShell).
- Recommend filing: M1 caret escapes (`^` stripped by cmd, not modeled).
- Recommend filing: M2 attached command/switch spellings (`cmd/c`, `md/note`) pending Windows-host confirmation.
- Related: #255 (prose redirect scope, F1), #256 (absolute-branch process-drive anchoring, F3), #257 (unrelated pre-existing `TestGetStatsEmpty` failure).

## Bottom line

The #254 change is sound in direction: deny-only, fail-closed, and Unix-verdict-neutral except for the safe tightening in O1. F2 is closed for the path it reported; the write-side class has documented residuals, with M1 and M2 the remaining spellings worth their own issues. L1 was real and is now closed by `595f411` with meaningful tests.
