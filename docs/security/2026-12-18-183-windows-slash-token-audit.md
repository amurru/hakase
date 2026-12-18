# Security audit: #183 Windows slash-token drive-root probe

- PR: #258 (branch `ai/opencode/183-windows-slash-token`, off main)
- Issue audited: #183 - sandbox Windows slash-token audit/execute divergence
- Date: 2026-12-18
- Lane: Full (trust-boundary change; exploit-path review required)
- Follow-up issues filed: #254 (F2, write-side divergence and TOCTOU rationale), #255 (F1, prose redirect escape), #256 (F3, process-drive anchoring in the absolute branch), #257 (pre-existing `TestGetStatsEmpty` failure, not a security finding, recorded for routing)
- Scope: `git diff main...ai/opencode/183-windows-slash-token` - `internal/sandbox/systemexec.go` (classifier widening to `unicode.IsSpace`, pure drive-root helpers, Windows-only existence probe wired into `auditPathTokenScoped`), `internal/sandbox/systemexec_helpers_table_test.go` (additive rows), new `internal/sandbox/systemexec_windows_slash_test.go`. No other production packages changed.

## Method

1. Staged scanner: `/home/amurru/.config/opencode/scripts/security-scan.sh --target . --lane full`, artifacts in `.security-reports/`.
2. Manual data-flow trace of every token form reaching `auditPathTokenScoped` (string form, explicit argv, attached/detached redirect targets, `env -S` splices), plus adversarial construction against the child's real resolution (cmd.exe redirect parsing, Win32 path normalization, drive selection, 8.3 names, junctions, ADS).
3. Static verification of helpers and consistency of the audit `base` with `cmd.Dir`. Execution gates (`go test`, `go vet`, Windows CI) were not run from this session (shell allowlist); the reviewer verdict (approve, all specs met) plus the branch's `windows` CI job are the execution proof. All child-behavior exploit steps are flagged "needs manual verification" for a real Windows host.

## Staged scanner - triaged, no verified findings in the diff

- gitleaks (13): 9 in `*_test.go` fixtures (synthetic keys, e.g. `internal/agent/audit_chain_test.go:32-33`), 4 in `internal/util/redact.go` - the redaction regex patterns themselves. All pre-existing on main, none in the diff. False positives.
- semgrep (14): urllib audits in `.agents/skills/` scripts, `internal/mcp/install.go:174` (bounded via `io.LimitReader` - mitigated), `internal/sandbox/procattr_windows.go:57-58` (`unsafe` in the standard `CreateProcess` syscall pattern). All pre-existing, out of diff.
- osv-scanner: 0 findings (96 Go + 367 pnpm packages).
- trivy-config (1): Dockerfile HEALTHCHECK (LOW), pre-existing.
- trivy-fs: FAILED - vulnerability DB download timed out (network), not a finding. Dependency CVE coverage fell back to osv-scanner (clean).

## Findings (prioritized)

### F1 - HIGH (pre-existing, adjacent to the lane's boundary; needs manual verification for cmd behavior) - follow-up #255

**Prose exemption lets quoted redirect targets escape the sandbox with deny-only checks**

- Location: `internal/sandbox/systemexec.go:4549-4559` (prose predicate + `requireScope && !prose` relay), `:4602-4620` (relative branch), `:4745` (scope skip).
- CWE-22 / class: path confinement bypass via mis-classified shell token. Trust boundary: untrusted shell-form command string (agent/prompt-injection) -> audit verdict -> cmd.exe child FS writes.
- Evidence: a token carrying both an operator and whitespace is classified as free-text prose (`prose := allowProse && strings.ContainsAny(tok, " \t\r\n")`, :4550); every piece split out of it is audited with `requireScope=false`, so `auditCandidatePaths` applies only deny-root/basename checks (:4745) and the relative branch's read-root confinement never runs. But when that token is a quoted redirect target, cmd opens it as a real file - it is not free text. `SplitCommandTokens` (:4874-4901) strips quotes and keeps the quoted span (spaces, `&&` included) as one token, so the quoted target reaches the operator split.
- Exploit path:
  1. Attacker (approved `system_exec`, shell form): `echo x>"..\..\..\..\Windows\Temp\pwned && y"`
  2. Tokenizer yields the single token `x>..\..\..\..\Windows\Temp\pwned && y`; `splitAuditRedirectTargets` splits at `>` and `&&` -> pieces `x`, `..\..\..\..\Windows\Temp\pwned`, `y`; whitespace present -> prose -> `requireScope=false`.
  3. Piece 2 takes the relative branch: `Join(C:\ws, ..\..\..\..\Windows\Temp\pwned)` -> `C:\Windows\Temp\pwned`, canonicalizes, passes deny checks only -> ALLOW. (`checkPathAlias` skips `..` components by design; the `requireScope=true` variant of the same command is denied - the bypass is exactly the prose flag.)
  4. Child: cmd /D /C attaches the redirect to the quoted target and CreateFiles `..\..\..\..\Windows\Temp\pwned && y` relative to `C:\ws` -> writes `C:\Windows\Temp\pwned && y`, outside every read root.
- Impact: write-anywhere the child user can write, plus read-back of self-written files via `type "/Users and more && echo"`-shaped spellings (same prose exemption). The prose flag is triggered by whitespace ANYWHERE in the token, not only inside the quoted target: the unquoted-tail form `findstr . </secret&echo" x"` yields the clean piece `/secret` audited with `requireScope=false` (the quoted `" x"` tail supplies the space). A clean-named pre-existing file outside the read roots (but not under a deny root or denied basename) can therefore still be read, and a redirect of the same shape can overwrite one - the "names are always polluted with operator+space characters" constraint does not hold. Still a genuine write- and read-confinement escape (persistence in `C:\Windows\Temp`, startup folders, etc.). The prose redirection gap is tracked in #255.
- Remediation: a redirect operator inside a token means the shell opens the following span - treat pieces after `>`/`<`/`2>` etc. as paths, not prose. Only quoted spans without operators are free text (commit messages). Needs its own lane; not introduced or worsened by this diff (the blueprint explicitly preserved the prose contract), but it sits on the exact drive-root divergence this lane closes.
- Verification: audit-side ALLOW verified by code trace end to end; the cmd quote/redirect resolution steps need a real Windows host.

### F2 - MEDIUM (lane-relevant residual; code-verified audit side, needs manual verification for child behavior) - follow-up #254

**Write-side divergence: the probe's "not exists -> allow" verdict lets the child create files at the drive root, and the documented TOCTOU accept rationale is unsound**

- Location: `internal/sandbox/systemexec.go:4811-4816` (only `fs.ErrNotExist` returns nil); TOCTOU rationale `:4784-4788`.
- CWE-22 / class: audit/execute divergence, false ALLOW for write operands. Trust boundary: untrusted shell-form command string -> audit verdict -> cmd.exe child FS writes.
- Evidence: the probe denies only when the drive-rooted interpretation exists. For a creation-write the target does not exist yet, so the probe returns nil and the relative branch approves the in-workspace interpretation - while cmd's own redirect resolves `/word` against the drive root (the exact Win32 behavior this lane is premised on).
- Exploit path:
  1. `echo x > /note` (or attached `echo x>/note`) with `C:\note` absent.
  2. Token `/note`: switch-shaped (no dot/separator/space) -> probe computes `C:\note`, Lstat -> `ErrNotExist` -> nil (:4813-4815); relative branch approves `C:\ws\note` (in root).
  3. Child: cmd opens `/note` -> creates `C:\note` at the drive root, outside the sandbox.
  4. Read-back through `/note` is then denied (probe now finds it existing, out of scope) - a write-confinement violation, not an exfil loop. Same direction via `md /note` (directory creation).
- Impact: arbitrary-content files at the workspace drive's root, extensionless single-word names, creation only (existing out-of-scope names like `/Users`, `/Windows`, `/boot` are probed and denied). Second-order value on shared hosts (files land where non-sandboxed processes/users can consume them).
- Why the accept rationale is unsound: the doc comment (:4784-4788) justifies the TOCTOU residual with "creating a file on the drive root requires an actor outside the sandbox (writes there are themselves denied)". That is false for precisely the name class the probe leaves alone: the sandboxed actor creates the drive-root file in the same command through cmd's redirect, with no TOCTOU at all. Spellings the audit treats as absolute (`C:\note`, `\note`, `/note.txt`, `/a/b`) are indeed denied - but `/note` is not.
- Remediation: (a) at minimum, correct the rationale text; (b) better: pass write-context into the probe - a switch-shaped token that is a redirect/write target should fail closed even when the candidate is absent (the audit already knows the token was redirect-stripped); `type out > /Users` already denies when the target exists, so this only removes the creation case. Pre-existing before this diff, but the probe was the designated closure for this divergence class.
- Verification: audit-side allow fully code-verified (the new test "absent candidate falls through to relative audit" even pins it); cmd redirect resolution of `/word` needs a Windows host.

### F3 - MEDIUM (pre-existing; needs manual verification on a multi-drive host) - follow-up #256

**Absolute branch anchors volume-less rooted path-shaped tokens to the process drive, not the child's drive**

- Location: `internal/sandbox/pathcanonical_windows.go:163` (`filepath.Abs`) via `internal/sandbox/systemexec.go:4643-4647`.
- CWE-22 / class: probe/exec drive divergence. Trust boundary: audit verdict vs child FS open.
- Evidence: the new probe correctly selects the child's drive (`relativeBase`, matching `cmd.Dir` - verified: both derive from `WorkspaceRoots[0]`/`ResolveScopedPath`, `sandbox.go:561`, `systemexec.go:4081-4092`, `:800-815`). But path-shaped tokens (`/Users/x`, `/config.json`, `\word`) take the absolute branch, where `canonicalizePath` anchors volume-less rooted paths via `filepath.Abs` = the hakase process current drive.
- Exploit path (multi-drive host: process on `C:`, workspace on `D:`):
  1. `type /Windows/System32/drivers/etc/hosts`
  2. `windowsSlashTokenIsPath` -> path-shaped -> absolute branch -> canonicalizes to `C:\Windows\System32\drivers\etc\hosts` (process drive) -> within `trustedExecDirs` -> ALLOW.
  3. Child (cwd `D:\ws`) opens `D:\Windows\System32\drivers\etc\hosts` - e.g. a dual-boot disk, backup image, or mounted VHDX - outside every read root, admitted only because its `C:` namesake is trusted.
- Impact: reads (and writes) on the workspace drive admitted by the process drive's spelling. Note the asymmetry this lane created: switch-shaped `/word` is now checked on the correct (child) drive while `/word/x` is not - an attacker who wants the `D:` interpretation uses the multi-segment spelling when the `C:` one is admitted. Most single-drive hosts are unaffected (both drives coincide); out-of-scope spellings deny fail-closed.
- Remediation: anchor volume-less rooted tokens to the audit base's drive before canonicalization (reuse the `windowsSlashTokenDriveRootPath` math for the multi-segment case), or fold into a follow-up lane. Not introduced by this diff.
- Verification: code-verified divergence; wrong-allow needs a multi-drive Windows host.

## Exploit-path review results for the changed boundary

No path found (verified clean):

- Probe/exec path identity for switch-shaped tokens. The probe candidate is `X:\seg` where `seg` is the token segment up to the first colon and cannot be empty or contain separators, dots, colons, control bytes, or any Unicode space (defense-in-depth re-validation in `windowsSlashTokenDriveRootProbePath`). A colon-bearing token (e.g. robocopy `/R:3`) is Win32's drive-root ADS spelling (`C:\R:3`) as well as a switch, so the probe stats the pre-colon base file (`C:\R`): a stream on an existing out-of-scope drive-root file is still denied, while an absent pre-colon name keeps a genuine switch green. Win32 open-time transforms are all covered: trailing dot/space stripping impossible (no dots/spaces), an existing drive-root ADS base file is probed (an absent base cannot be read; write-creation is F2/#254), device prefixes rejected earlier by `checkPathAliasGlobal`, 8.3 names and case folded by `canonicalizePath`/`within`, junctions/symlinks resolved by `canonicalizePath` + `resolveWithSymlinks`. Probe Lstat path == child open path for the non-colon case; for a colon token the probe checks the base file the stream attaches to.
- Fail-closed discipline. Only `fs.ErrNotExist` returns nil (Go's Windows `syscall.Errno` maps both `ERROR_FILE_NOT_FOUND`/`ERROR_PATH_NOT_FOUND`); `fi == nil` guarded (`:4818`), canonicalization failure denied (`:4821-4823`), UNC/volume-less base denied (`:4807-4809`), `os.Getwd` failure denied (`:4801-4803`). No fail-open path found.
- Verdict direction. Probe is deny-only; absolute branch, `checkPathAlias(Global)`, UNC branch, prose contract untouched (confirmed by diff). Compatibility pin `TestWindowsSlashSwitchesAreNotDriveRootPaths` unmodified (empty diff for it).
- Coverage of all token forms. String form, explicit argv (`allowProse=false` keeps full confinement), attached/detached redirects, `env -S` splices - all route through the probe; the new Windows test pins argv/shell/redirect forms (plus colon-bearing switches and the undeterminable-drive case). Limitation: a redirect target split out of a whitespace-carrying shell token is prose (`requireScope=false`), and the probe passes that flag through, so for it the probe applies only the deny-root/denied-basename checks - an existing out-of-scope drive-root path such as `/secret` (e.g. from `findstr . </secret&echo" x"`) is not read-root-confined; that prose redirection gap is tracked in #255.
- Drive selection. `base == ""` falls back to process cwd, which is exactly the child's inherited cwd in that case; workingDir override resolves identically for audit and `cmd.Dir`. Consistent.
- Unix behavior. GOOS-gated call site (`:4597`) + pure helpers; Unix paths bit-identical.
- Extensionless deny coverage. `/jwt-secret` -> `C:\jwt-secret` probed; an existing candidate is denied via `auditCandidatePaths` (deny roots + case-insensitive `deniedBasename`, `sandbox.go:600-616`). Absent candidates are harmless to read (child open fails).
- Unicode-space fix (WIN183-001). `/a<NBSP>b` now takes the absolute branch (deny when out of scope) instead of the previously exploitable relative allow. Correct direction, table-tested cross-GOOS.

Residuals assessed:

- Mid-line drive change (`cd /d D:\readroot && type /word`, documented `:4790-4794`): accepted residual is defensible - the `cd /d` target itself must be admitted (absolute, read-root-checked), and on real hosts the initial-drive probe masks common words (`C:\Users` exists -> deny). Exploitation needs a multi-drive host, an admitted second-drive dir, and a sensitive extensionless name absent on the initial drive but present on the target drive. Same class as the pre-existing absence of cd-tracking in the non-git path audit. Acceptable for this lane; the rationale should reference that gap.
- TOCTOU (read direction): acceptable as a residual, but the stated rationale is wrong - see F2.
- Hermetic seam `windowsDriveRootLstat` (`:4752-4755`): test-only risk, mirrors the existing `globPaths` seam; package-private, never assigned in production, restored via `t.Cleanup`, no `t.Parallel`. Not a finding.
- Switch availability regression (`dir /s` denies on a host with a real `C:\s`): by design, fail-closed, documented (blueprint risk #5).

## Boundary coverage table

| Trust boundary | Verdict |
|---|---|
| Shell-form command string -> audit -> cmd.exe child (bare switch tokens) | Reviewed; probe/exec consistent; no path found |
| Shell-form redirect targets -> child FS open | Path found: F1 (prose, pre-existing), F2 (write-creation, lane residual) |
| Explicit argv -> audit -> direct child | Reviewed; no path found (prose never applies) |
| `env -S` payloads -> recursive audit | Reviewed; no path found |
| Probe drive selection vs child cwd drive | Reviewed; consistent; no path found |
| Path-shaped volume-less tokens vs child drive | Path found: F3 (pre-existing) |
| Mid-line `cd /d` drive change | Residual, documented; acceptable with rationale caveat |
| Prose (`requireScope=false`) contract | Reviewed; path found (F1); preserved unchanged by this diff |
| Non-Windows (Unix) behavior | Reviewed; bit-identical; no path found |
| Test seam mutability | Reviewed; test-only; no production path |
| Scanner lane (secrets/deps/IaC) | Triaged; no verified findings in the diff |

## Bottom line

The #183 change itself is sound - fail-closed, deny-only, probe/exec-consistent for its token class, with the pinned compatibility contract intact. The verified risks are the unsound write-side rationale it now documents (F2, #254), and two pre-existing divergences on the same boundary it deliberately did not widen (F1, #255; F3, #256). All three need a real Windows host for the child-side PoC steps. The unrelated pre-existing `TestGetStatsEmpty` failure is recorded as #257 for routing; it is not a security finding.
