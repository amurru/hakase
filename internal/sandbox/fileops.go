// fileops.go - file operation tools for the general-purpose agent:
// read_file, write_file, patch (targeted edits), and search_files.
//
// Workspace confinement: when the package-level CurrentSandbox is non-nil
// and its Mode is not SandboxModeOff, all path resolution goes through
// (*SandboxConfig).resolveScopedPath, which confines reads to read roots
// and writes to workspace roots (deny roots always rejected). When
// CurrentSandbox is nil (the default), paths resolve via the legacy
// resolveTaskPath/resolvePath logic, preserving backward compatibility.
package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"

	"amurru/hakase/internal/interfaces"
	"amurru/hakase/internal/permissions"
	"amurru/hakase/internal/util"
)

// maxSearchFileSize caps how large a file search_files will scan (5 MB).
// Larger files are skipped to keep the walk fast and bounded.
const maxSearchFileSize = 5 << 20

// maxSearchEntries caps the total number of directory + file entries
// search_files will visit in a single walk. When exhausted, the walk
// stops and the result is marked Truncated. This bounds the worst-case
// scan over huge or pathological directory trees (e.g. mounted drives
// throwing I/O errors).
const maxSearchEntries = 50000

// SearchTimeout is the per-call wall-clock deadline for search_files.
// On expiry the walk stops gracefully and partial matches are returned
// with Truncated: true (no error). It is a package var so tests can
// inject a tiny deadline.
var SearchTimeout = 30 * time.Second

// ReadFileInput is the input schema for the read_file tool.
type ReadFileInput struct {
	Path   string `json:"path"             doc:"Path to the file to read (absolute or relative to the working directory)"`
	Offset int    `json:"offset,omitempty" doc:"1-based line number to start reading from (defaults to 1)"`
	Limit  int    `json:"limit,omitempty"  doc:"Maximum number of lines to return (defaults to the whole file, capped at 2000)"`
}

// ReadFileOutput is the output schema of the read_file tool.
type ReadFileOutput struct {
	Path      string `json:"path"      doc:"Resolved absolute path of the file that was read"`
	Content   string `json:"content"   doc:"File contents, restricted to the requested line range"`
	Lines     int    `json:"lines"     doc:"Total number of lines in the file"`
	Offset    int    `json:"offset"    doc:"The 1-based line number the returned content starts at"`
	Truncated bool   `json:"truncated" doc:"True if the file has more lines than the returned range"`
	// Context is a project context hint (AGENTS.md) for the file's
	// directory, attached when one exists below the workspace root and has
	// not already been attached this session. Omitted when empty.
	Context string `json:"context,omitempty" doc:"Project context hint (AGENTS.md) for the file's directory, when one exists"`
}

// WriteFileInput is the input schema for the write_file tool.
type WriteFileInput struct {
	Path      string `json:"path"               doc:"Path of the file to write (absolute or relative to the working directory)"`
	Content   string `json:"content"            doc:"Full content to write to the file"`
	Overwrite *bool  `json:"overwrite,omitempty" doc:"Allow overwriting an existing file (defaults to false)"`
}

// WriteFileOutput is the output schema of the write_file tool.
type WriteFileOutput struct {
	Path         string `json:"path"          doc:"Resolved absolute path of the file that was written"`
	BytesWritten int64  `json:"bytes_written" doc:"Number of bytes written to disk"`
	Created      bool   `json:"created"       doc:"True if a new file was created, false if an existing file was overwritten"`
}

// PatchInput is the input schema for the patch tool (targeted edits).
type PatchInput struct {
	Path       string `json:"path"               doc:"Path of the file to edit (absolute or relative to the working directory)"`
	OldString  string `json:"old_string"         doc:"Exact text to find; must match the file content byte-for-byte, including whitespace and newlines"`
	NewString  string `json:"new_string"         doc:"Replacement text"`
	ReplaceAll *bool  `json:"replace_all,omitempty" doc:"Replace every occurrence of old_string instead of only the first (defaults to false)"`
}

// PatchOutput is the output schema of the patch tool.
type PatchOutput struct {
	Path     string `json:"path"     doc:"Resolved absolute path of the file that was edited"`
	Replaced int    `json:"replaced" doc:"Number of occurrences that were replaced"`
	Matches  int    `json:"matches"  doc:"Total number of occurrences of old_string found in the file"`
}

// SearchFilesInput is the input schema for the search_files tool.
type SearchFilesInput struct {
	Pattern    string                 `json:"pattern"              doc:"Regular expression (RE2 syntax) to match against file contents"`
	Path       string                 `json:"path,omitempty"       doc:"Directory to search recursively (defaults to the working directory)"`
	Include    util.StrictStringSlice `json:"include,omitempty"    doc:"Optional glob patterns (Go filepath.Match syntax, e.g. *.go) to filter file names; when empty, all files are searched. JSON array of strings; must be a real JSON array, never a stringified array."`
	OutputMode string                 `json:"output_mode,omitempty" doc:"'content' (default) shows matching lines, 'files_with_matches' lists unique file paths, 'count' shows the number of matches per file"`
	HeadLimit  int                    `json:"head_limit,omitempty" doc:"Maximum number of results to return (defaults to 100 when 0 or unset)"`
}

// SearchMatch describes a single search result.
type SearchMatch struct {
	Path    string `json:"path"              doc:"Path of the file containing the match"`
	Line    int    `json:"line"              doc:"1-based line number of the match (0 in files_with_matches mode)"`
	Content string `json:"content,omitempty" doc:"Text of the matching line (content mode only)"`
	Count   int    `json:"count,omitempty"   doc:"Number of matches in the file (count mode only)"`
}

// SearchFilesOutput is the output schema of the search_files tool.
type SearchFilesOutput struct {
	Matches   []SearchMatch `json:"matches"   doc:"Matching files and lines"`
	Total     int           `json:"total"     doc:"Total number of results"`
	Truncated bool          `json:"truncated" doc:"True if the result list was capped by head_limit"`
	// Context is a project context hint (AGENTS.md) for the search root
	// directory, attached when one exists below the workspace root and has
	// not already been attached this session. Omitted when empty.
	Context string `json:"context,omitempty" doc:"Project context hint (AGENTS.md) for the search root, when one exists"`
}

// SaveSkillGateFunc, when set (wired by the agent package in
// SetupRunner), routes Python-skill-library denials through the unified
// save_skill provenance gate (flow deny-wins + code/description joint
// binding + fresh update approval). write_file/patch never persist
// executable skills even when the gate passes - registry and joint
// binding stay owned by save_skill - but evaluating the gate here keeps
// the flow/provenance legs from drifting from the static suffix check.
// Nil (sandbox unit tests, agent unwired) falls back to the static
// confinement refusal (fail-closed either way).
var SaveSkillGateFunc func(ctx context.Context, name, code, description string) error

// skillGateName derives the candidate skill name for the unified gate
// from a confined path (extension stripped; registry names carry no
// suffix). Names the gate rejects (skills.json, __init__) stay refused.
func skillGateName(absPath string) string {
	base := filepath.Base(absPath)
	if i := strings.LastIndexByte(base, '.'); i > 0 {
		base = base[:i]
	}
	return base
}

// EffectiveWriteRoot resolves the S24 confined root for tool writes:
// the per-task sandbox root when known, otherwise the workspace root from
// ctx (fail-closed: "" when no sandbox applies, callers fall back to the
// rootless choke). Centralizes the M1 guarantee that the confined InRoot
// variant owns the write whenever a root is known.
func EffectiveWriteRoot(ctx context.Context, sandboxRoot string) string {
	if sandboxRoot != "" {
		return sandboxRoot
	}
	if sb := ConfigFrom(ctx); sb != nil {
		return sb.WorkspaceRoot()
	}
	return ""
}

// createFileOpsTools builds the four-tool file operations toolset shared by
// the general-purpose agent. All tools operate on absolute or
// working-directory-relative paths. When a sessionManager and taskID are
// provided, file operations are scoped to the per-task sandbox root.
func CreateFileOpsTools(log interfaces.LogFunc, sessionManager ExecSessionProvider, taskID string) ([]tool.Tool, error) {
	// Determine the sandbox root for this task, if a session
	// manager and task ID are available.
	sandboxRoot := ""
	if sessionManager != nil && taskID != "" {
		fos := sessionManager.GetFileOps(taskID, "")
		if fos != nil {
			if f, ok := fos.(*fileOpsInfo); ok {
				sandboxRoot = f.RootDir
			}
		}
	}
	// read_file: read whole files or a line range.
	readTool, err := util.NewDocTool(functiontool.Config{
		Name:        "read_file",
		Description: "Reads the contents of a file, optionally restricted to a line range (offset/limit) for large files.",
	}, func(ctx agent.Context, input ReadFileInput) (ReadFileOutput, error) {
		return readFileContent(ctx, input, sandboxRoot, log)
	})
	if err != nil {
		return nil, err
	}

	// write_file: create new files, or overwrite existing ones when allowed.
	writeTool, err := util.NewDocTool(functiontool.Config{
		Name:        "write_file",
		Description: "Creates a new file with the given content (creating parent directories as needed), or overwrites an existing file when overwrite=true.",
	}, func(ctx agent.Context, input WriteFileInput) (WriteFileOutput, error) {
		path, err := taskResolve(ctx, input.Path, true, sandboxRoot)
		if err != nil {
			return WriteFileOutput{}, err
		}
		overwrite := false
		if input.Overwrite != nil {
			overwrite = *input.Overwrite
		}
		// S28 skills confinement (deny-first): the executable Python skill
		// library is save_skill's domain (provenance-gated, S16). A direct
		// write_file/patch into it would persist unproven code, so it
		// refuses before any write - and before the Stat below, so a
		// confined path denies even when the Stat would fail first.
		// Checked before MkdirAll so deny always wins over the write.
		// R32 reroute: the unified save_skill gate evaluates first
		// (flow/provenance legs cannot drift from this static check);
		// write_file still never persists executable skills (registry +
		// joint binding stay owned by save_skill), so a passing gate
		// still refuses here with the save_skill alternative named.
		if err := denySkillsWrite(path); err != nil {
			if SaveSkillGateFunc != nil {
				// M5 non-interactive reroute: evaluate the unified
				// gate without prompting (forWriteTool mode) - a
				// passing gate still refuses below with the
				// save_skill alternative, so prompting here would
				// raise an approval and then deny anyway.
				if gerr := SaveSkillGateFunc(RerouteNoPromptCtx(ctx), skillGateName(path), input.Content, ""); gerr != nil {
					return WriteFileOutput{}, gerr
				}
			}
			return WriteFileOutput{}, err
		}
		created := false
		if _, err := os.Stat(path); err == nil {
			if !overwrite {
				return WriteFileOutput{}, fmt.Errorf("file %q already exists; set overwrite=true to replace it", path)
			}
		} else if !os.IsNotExist(err) {
			return WriteFileOutput{}, fmt.Errorf("failed to stat file %q: %w", path, err)
		} else {
			created = true
		}

		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return WriteFileOutput{}, fmt.Errorf("failed to create parent directories for %q: %w", path, err)
		}
		// S24: scoped exclusive write (O_EXCL create-only, O_NOFOLLOW
		// always) - the pre-check Stat above is advisory; the exclusive
		// open is the atomic guarantee. The confined InRoot owns the
		// write whenever a root is known (M1): the per-task root when
		// set, otherwise the workspace root from ctx; the rootless
		// choke applies only when no root resolves.
		root := EffectiveWriteRoot(ctx, sandboxRoot)
		if root != "" {
			if rel, rerr := filepath.Rel(root, path); rerr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				if _, serr := ScopedWriteFileInRoot(root, rel, []byte(input.Content), 0644, overwrite); serr != nil {
					return WriteFileOutput{}, fmt.Errorf("failed to write file %q: %w", path, serr)
				}
			} else if _, serr := ScopedWriteFile(path, []byte(input.Content), 0644, overwrite); serr != nil {
				return WriteFileOutput{}, fmt.Errorf("failed to write file %q: %w", path, serr)
			}
		} else if _, err := ScopedWriteFile(path, []byte(input.Content), 0644, overwrite); err != nil {
			return WriteFileOutput{}, fmt.Errorf("failed to write file %q: %w", path, err)
		}
		if log != nil {
			action := "created"
			if !created {
				action = "overwrote"
			}
			log(fmt.Sprintf("📝 [fileops] %s %s (%d bytes)", action, path, len(input.Content)))
		}
		return WriteFileOutput{
			Path:         path,
			BytesWritten: int64(len(input.Content)),
			Created:      created,
		}, nil
	})
	if err != nil {
		return nil, err
	}

	// patch: targeted string replacement inside an existing file.
	patchTool, err := util.NewDocTool(functiontool.Config{
		Name:        "patch",
		Description: "Makes a targeted edit in an existing file by replacing old_string with new_string. Read the file first so old_string matches exactly.",
	}, func(ctx agent.Context, input PatchInput) (PatchOutput, error) {
		if input.OldString == "" {
			return PatchOutput{}, fmt.Errorf("old_string must not be empty")
		}
		path, err := taskResolve(ctx, input.Path, true, sandboxRoot)
		if err != nil {
			return PatchOutput{}, err
		}
		// S28 skills confinement (deny-first, before any read): patching
		// skill code refuses the same as write_file, and a confined
		// missing file denies instead of surfacing a read error. R32
		// reroute: the unified save_skill gate evaluates first (the
		// candidate content is the replacement text); patch still never
		// persists executable skills.
		if err := denySkillsWrite(path); err != nil {
			if SaveSkillGateFunc != nil {
				// M5 non-interactive reroute (same as write_file).
				if gerr := SaveSkillGateFunc(RerouteNoPromptCtx(ctx), skillGateName(path), input.NewString, ""); gerr != nil {
					return PatchOutput{}, gerr
				}
			}
			return PatchOutput{}, err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return PatchOutput{}, fmt.Errorf("failed to read file %q: %w", path, err)
		}
		content := string(data)
		matches := strings.Count(content, input.OldString)
		if matches == 0 {
			return PatchOutput{}, fmt.Errorf("old_string not found in %q; read the file first to copy the exact text", path)
		}

		replaceAll := false
		if input.ReplaceAll != nil {
			replaceAll = *input.ReplaceAll
		}
		var updated string
		replaced := 1
		if replaceAll {
			updated = strings.ReplaceAll(content, input.OldString, input.NewString)
			replaced = matches
		} else {
			updated = strings.Replace(content, input.OldString, input.NewString, 1)
		}

		// S24: scoped write (O_NOFOLLOW) - a planted symlink refuses
		// instead of redirecting the patch. The confined InRoot owns
		// the write whenever a root is known (M1: per-task root, else
		// workspace root from ctx); the rootless choke applies only
		// when no root resolves.
		root := EffectiveWriteRoot(ctx, sandboxRoot)
		if root != "" {
			if rel, rerr := filepath.Rel(root, path); rerr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				if _, serr := ScopedWriteFileInRoot(root, rel, []byte(updated), 0644, true); serr != nil {
					return PatchOutput{}, fmt.Errorf("failed to write file %q: %w", path, serr)
				}
			} else if _, serr := ScopedWriteFile(path, []byte(updated), 0644, true); serr != nil {
				return PatchOutput{}, fmt.Errorf("failed to write file %q: %w", path, serr)
			}
		} else if _, err := ScopedWriteFile(path, []byte(updated), 0644, true); err != nil {
			return PatchOutput{}, fmt.Errorf("failed to write file %q: %w", path, err)
		}
		if log != nil {
			log(fmt.Sprintf("🔧 [fileops] Patched %s (%d/%d occurrences replaced)", path, replaced, matches))
		}
		return PatchOutput{Path: path, Replaced: replaced, Matches: matches}, nil
	})
	if err != nil {
		return nil, err
	}

	// search_files: recursive regex search over file contents.
	searchTool, err := util.NewDocTool(functiontool.Config{
		Name:        "search_files",
		Description: "Recursively searches file contents in a directory for a regular expression, returning matching files and lines (content), unique file paths (files_with_matches), or per-file match counts (count).",
	}, func(ctx agent.Context, input SearchFilesInput) (SearchFilesOutput, error) {
		re, err := regexp.Compile(input.Pattern)
		if err != nil {
			return SearchFilesOutput{}, fmt.Errorf("invalid pattern %q: %w", input.Pattern, err)
		}
		root := input.Path
		if root == "" {
			root = "."
		}
		// High loop 5 single identity: the search root resolves with
		// action "grep" (the same action flowMapTool binds for
		// search_files), so the base/flow lookups and the downstream
		// grant consume share one identity.
		rootAbs, err := taskResolveWithAction(ctx, root, "grep", false, sandboxRoot)
		if err != nil {
			return SearchFilesOutput{}, err
		}
		info, err := os.Stat(rootAbs)
		if err != nil {
			return SearchFilesOutput{}, fmt.Errorf("failed to stat search root %q: %w", rootAbs, err)
		}
		if !info.IsDir() {
			return SearchFilesOutput{}, fmt.Errorf("search path %q is not a directory", rootAbs)
		}

		mode := input.OutputMode
		switch mode {
		case "", "content", "files_with_matches", "count":
		default:
			return SearchFilesOutput{}, fmt.Errorf("invalid output_mode %q (valid: content, files_with_matches, count)", mode)
		}
		if mode == "" {
			mode = "content"
		}

		var matches []SearchMatch
		truncated := false

		// Default head_limit to 100 when unset so unbounded searches
		// (the common case when the model omits the field) are capped.
		headLimit := input.HeadLimit
		if headLimit <= 0 {
			headLimit = 100
		}

		// Per-tool deadline: bound the walk even when the tree is
		// pathologically large (e.g. mounted drives throwing I/O errors).
		// On expiry we stop gracefully and return partial results.
		// We derive from context.Background() rather than ctx because the
		// ADK ContextMock used in tests panics on Deadline()/Done(); the
		// walk deadline is a per-tool guardrail independent of the agent
		// context's own cancellation.
		walkCtx, cancel := context.WithTimeout(context.Background(), SearchTimeout)
		defer cancel()

		entriesVisited := 0

		walkErr := filepath.WalkDir(rootAbs, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil // skip unreadable entries
			}
			// Scan budget: count every entry visited (dirs + files).
			entriesVisited++
			if entriesVisited >= maxSearchEntries {
				truncated = true
				return filepath.SkipAll
			}
			// Per-tool deadline check.
			if walkCtx.Err() != nil {
				return walkCtx.Err()
			}
			if d.IsDir() {
				if path != rootAbs && (d.Name() == ".git" || d.Name() == ".venv" || d.Name() == "node_modules") {
					return filepath.SkipDir
				}
				return nil
			}
			if !includeFile(d.Name(), []string(input.Include)) {
				return nil
			}
			fi, err := d.Info()
			if err != nil || fi.Size() > maxSearchFileSize {
				return nil
			}
			matches = append(matches, searchFile(path, re, mode)...)

			if len(matches) >= headLimit {
				matches = matches[:headLimit]
				truncated = true
				return filepath.SkipAll
			}
			return nil
		})
		if walkErr != nil {
			// Deadline/cancel: return partial results, not an error.
			if errors.Is(walkErr, context.DeadlineExceeded) || errors.Is(walkErr, context.Canceled) {
				truncated = true
			} else {
				return SearchFilesOutput{}, fmt.Errorf("search walk failed: %w", walkErr)
			}
		}
		return SearchFilesOutput{Matches: matches, Total: len(matches), Truncated: truncated, Context: safeSubdirHint(rootAbs)}, nil
	})
	if err != nil {
		return nil, err
	}

	return []tool.Tool{readTool, writeTool, patchTool, searchTool}, nil
}

// taskResolve is the path-resolution entry point for all file-ops tools.
// When the sandbox that applies to ctx (a context-scoped override for
// project-bound runs, else CurrentSandbox) is active (non-nil and not off),
// it delegates to (*SandboxConfig).resolveScopedPath for workspace
// confinement. Otherwise it falls back to the legacy resolveTaskPath
// behavior (sandbox-root join or plain resolvePath). The write flag
// selects write vs read containment in sandbox mode.
func taskResolve(ctx context.Context, path string, write bool, sandboxRoot string) (string, error) {
	action := "read"
	if write {
		action = "edit"
	}
	return taskResolveWithAction(ctx, path, action, write, sandboxRoot)
}

// taskResolveWithAction is taskResolve with an explicit policy action
// (High loop 5 single identity): the search_files tool resolves its root
// with action "grep" so the base Lookup, the flow LookupWithLabel and the
// downstream grant consume all use the same action the agent
// pre-dispatch bound (flowMapTool "search_files" -> "grep"). Reads use
// "read", writes use "edit". The write flag still selects write vs read
// containment in sandbox mode.
func taskResolveWithAction(ctx context.Context, path, action string, write bool, sandboxRoot string) (string, error) {
	var resolved string
	if sb := ConfigFrom(ctx); sb != nil && sb.Mode != SandboxModeOff {
		r, err := sb.ResolveScopedPath(path, write)
		if err != nil {
			return "", err
		}
		resolved = r
	} else {
		r, err := resolveTaskPath(path, sandboxRoot)
		if err != nil {
			return "", err
		}
		resolved = r
	}
	// H1: approval.mode=deny refuses file access too (file tools never
	// reach ApproveExec, so the mode must be enforced here).
	if ApprovalDenyAllFunc != nil && ApprovalDenyAllFunc() {
		return "", fmt.Errorf("path %q denied by approval.mode=deny", path)
	}
	// Permissions policy (PM-002): deny enforcement on the resolved
	// absolute path. Ask is left to the existing tool-risk approval path;
	// no installed policy = zero behavior change.
	if eff, rule, ok := permissions.Lookup(action, resolved); ok && rule != nil && eff == permissions.EffectDeny {
		suffix := ""
		if rule != nil {
			suffix = fmt.Sprintf(" (rule: %s %q)", rule.Action, rule.Resource)
		}
		return "", fmt.Errorf("path %q denied by permissions policy%s", resolved, suffix)
	}
	// Flow Guard pre-dispatch (FG-003): a flow Deny never reaches the
	// filesystem; a flow Ask admits only with a one-shot human approval
	// threaded from the pre-dispatch (S9/H1). Reads/edits are usually
	// sources (delta, enforced post-admission in Phase 2), but a
	// narrowed label with a requires failure (Ask) or an unknown sink
	// must not reach the filesystem without that approval: the
	// pre-dispatch callback already routed the Ask to the human, and
	// this layer consumes its grant. S9: no nil guard - a nil label
	// (present-but-unregistered session under v2) is fail-closed inside
	// LookupWithLabel (evaluated as narrowest), so skipping on nil would
	// fail open. Without a v2 policy the lookup reports ok=false and the
	// gate keeps exact v1 behavior.
	if eff, _, detail, ok := permissions.LookupWithLabel(flowLabelFromCtx(ctx), action, resolved); ok && detail != "" && eff != permissions.EffectAllow {
		if eff == permissions.EffectDeny {
			return "", fmt.Errorf("path %q denied by flow guard: %s", resolved, detail)
		}
		// Ask: admit only with the pre-dispatch approval grant.
		label := flowLabelFromCtx(ctx)
		var version uint64
		if label != nil {
			version = label.Version
		}
		sessionID := ""
		if ctx != nil {
			sessionID = interfaces.SessionIDFromCtx(ctx)
		}
		if tryConsumeFileApproval(sessionID, action, path, version) {
			return resolved, nil
		}
		return "", fmt.Errorf("path %q denied by flow guard: %s", resolved, detail)
	}
	return resolved, nil
}

// resolveTaskPath scopes a path to the task sandbox root when set,
// otherwise falls back to normal absolute resolution.
func resolveTaskPath(path string, sandboxRoot string) (string, error) {
	if sandboxRoot == "" {
		return resolvePath(path)
	}
	abs, err := filepath.Abs(filepath.Join(sandboxRoot, path))
	if err != nil {
		return "", fmt.Errorf("failed to resolve path %q within sandbox %q: %w", path, sandboxRoot, err)
	}
	return abs, nil
}

// resolvePath converts a possibly-relative path into an absolute path.
func resolvePath(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("path must not be empty")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("failed to resolve path %q: %w", p, err)
	}
	return abs, nil
}

// splitLines splits file content into lines, ignoring a trailing newline.
func splitLines(s string) []string {
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// includeFile reports whether a file name matches any of the include globs.
// An empty include list matches everything.
func includeFile(name string, includes []string) bool {
	if len(includes) == 0 {
		return true
	}
	for _, pat := range includes {
		ok, err := filepath.Match(pat, name)
		if err == nil && ok {
			return true
		}
	}
	return false
}

// wrapUntrustedData calls the package-level WrapUntrustedDataFunc when set,
// returning the input unchanged (no-op) otherwise. Empty strings are passed
// through without wrapping to avoid model-context noise.
func wrapUntrustedData(s string) string {
	if s == "" {
		return s
	}
	if WrapUntrustedDataFunc != nil {
		return WrapUntrustedDataFunc(s)
	}
	return s
}

// appendEscapeNote emits the M3 model-legible escape note: WrapUntrustedData
// neutralizes smuggled framing tags (live brackets become ‹ ›), so the
// displayed content no longer matches the file bytes a patch old_string
// must carry. When neutralization fired, the note tells the model to use
// the original file bytes for edits. Clean content carries no note and
// read->patch round-trips byte-identically (pinned by test).
func appendEscapeNote(wrapped string) string {
	if strings.Contains(wrapped, "‹UNTRUSTED_DATA›") || strings.Contains(wrapped, "‹/UNTRUSTED_DATA›") {
		return wrapped + "\n[escape-note: framing tags in this file were escaped as ‹ › for safety; patch old_string must use the original file bytes, not the escaped display]"
	}
	return wrapped
}

// searchFile scans a single file with the compiled regex and returns matches
// shaped according to the output mode. Binary files and unreadable files
// produce no matches.
func searchFile(path string, re *regexp.Regexp, mode string) []SearchMatch {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil // binary file
	}

	switch mode {
	case "count":
		count := len(re.FindAll(data, -1))
		if count > 0 {
			return []SearchMatch{{Path: path, Count: count}}
		}
		return nil
	case "files_with_matches":
		if re.Match(data) {
			return []SearchMatch{{Path: path}}
		}
		return nil
	default: // content
		var out []SearchMatch
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		line := 0
		for sc.Scan() {
			line++
			text := sc.Text()
			if re.MatchString(text) {
				out = append(out, SearchMatch{Path: path, Line: line, Content: appendEscapeNote(wrapUntrustedData(text))})
			}
		}
		return out
	}
}

// readFileContent reads a file and returns ReadFileOutput with the content
// wrapped via wrapUntrustedData. It is a package-level function so tests can
// invoke the read logic directly without going through the ADK tool interface.
func readFileContent(ctx context.Context, input ReadFileInput, sandboxRoot string, log interfaces.LogFunc) (ReadFileOutput, error) {
	path, err := taskResolve(ctx, input.Path, false, sandboxRoot)
	if err != nil {
		return ReadFileOutput{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ReadFileOutput{}, fmt.Errorf("failed to read file %q: %w", path, err)
	}
	// Binary guard: dumping mangled bytes into model context wastes tokens
	// and invites misreads - e.g. an SVG embedded in a PNG's C2PA metadata
	// being taken for the image itself (same policy as the web files API).
	if len(data) > 0 && !utf8.Valid(data) {
		fileMIME := mime.TypeByExtension(filepath.Ext(path))
		if fileMIME == "" {
			fileMIME = "application/octet-stream"
		}
		if i := strings.IndexByte(fileMIME, ';'); i >= 0 {
			fileMIME = strings.TrimSpace(fileMIME[:i])
		}
		if log != nil {
			log(fmt.Sprintf("📖 [fileops] Read %s: binary file (%s, %d bytes), content withheld", path, fileMIME, len(data)))
		}
		return ReadFileOutput{
			Path:    path,
			Content: fmt.Sprintf("[binary file: %s, %d bytes - text content is not available. Use the vision tool to inspect images, or a script to process binary data.]", fileMIME, len(data)),
			Context: safeSubdirHint(filepath.Dir(path)),
		}, nil
	}
	lines := splitLines(string(data))
	total := len(lines)

	offset := input.Offset
	if offset < 1 {
		offset = 1
	}
	limit := input.Limit
	if limit < 1 || limit > 2000 {
		limit = 2000
	}
	if offset > total {
		offset = total + 1
	}
	end := offset + limit - 1
	if end > total {
		end = total
	}

	content := ""
	if offset <= total {
		content = strings.Join(lines[offset-1:end], "\n")
	}
	if log != nil {
		log(fmt.Sprintf("📖 [fileops] Read %s (%d lines total)", path, total))
	}
	return ReadFileOutput{
		Path:      path,
		Content:   appendEscapeNote(wrapUntrustedData(content)),
		Lines:     total,
		Offset:    offset,
		Truncated: end < total,
		Context:   safeSubdirHint(filepath.Dir(path)),
	}, nil
}
