// knowledge_tools.go - ADK tools for the knowledge base: save, recall, search,
// update, link, cite, list and lint.
package knowledge

import (
	hctx "amurru/hakase/internal/context"
	"amurru/hakase/internal/tracing"
	"amurru/hakase/internal/util"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
)

// ------------------- input/output structs ------------------------------------

// SaveKnowledgeInput is the input for the save_knowledge tool.
type SaveKnowledgeInput struct {
	Title      string                 `json:"title" doc:"Required. Display title for the note (slug is derived from it)."`
	Content    string                 `json:"content" doc:"Required. Markdown body content. [[wikilinks]] will be resolved and dangling targets reported."`
	Summary    string                 `json:"summary,omitempty" doc:"Optional one-line summary. When empty, a summary is derived automatically from the content and stored in frontmatter."`
	Tags       util.StrictStringSlice `json:"tags,omitempty" doc:"Optional JSON array of strings of tags for search filtering."`
	Sources    util.StrictStringSlice `json:"sources,omitempty" doc:"Optional JSON array of strings: source URLs or raw/ paths for provenance."`
	Confidence string                 `json:"confidence,omitempty" doc:"Optional confidence level: high, medium, or low."`
	Aliases    util.StrictStringSlice `json:"aliases,omitempty" doc:"Optional JSON array of strings of alternative names for resolution."`
	Status     string                 `json:"status,omitempty" doc:"Optional status: draft (default), permanent, or archived."`
}

// SaveKnowledgeOutput is the output for the save_knowledge tool.
type SaveKnowledgeOutput struct {
	Slug          string            `json:"slug" doc:"The kebab-case slug derived from the title."`
	Path          string            `json:"path" doc:"File path where the note was saved."`
	Summary       string            `json:"summary" doc:"Summary stored in the note frontmatter (provided or auto-derived)."`
	Excerpt       string            `json:"excerpt" doc:"Auto-extracted plain-text excerpt (first ~300 characters) used to link the note with related knowledge."`
	Related       []string          `json:"related" doc:"Slugs of existing notes auto-linked under the Related section."`
	Metadata      map[string]string `json:"metadata,omitempty" doc:"Structured metadata extracted from the content (e.g. GitHub project fields such as maintainers, stars, language)."`
	DanglingLinks []string          `json:"dangling_links" doc:"[[wikilink]] targets from the content that do not resolve to existing notes."`
	Message       string            `json:"message" doc:"Human-readable status."`
}

// RecallKnowledgeInput is the input for the recall_knowledge tool.
type RecallKnowledgeInput struct {
	Name string `json:"name" doc:"Required. Note slug, basename, or alias to recall."`
}

// RecallKnowledgeOutput is the output for the recall_knowledge tool.
type RecallKnowledgeOutput struct {
	Title         string            `json:"title" doc:"Display title from frontmatter."`
	Slug          string            `json:"slug" doc:"Note slug."`
	Content       string            `json:"content" doc:"Full markdown body."`
	Summary       string            `json:"summary" doc:"One-line summary from frontmatter."`
	Backlinks     []string          `json:"backlinks" doc:"Slugs of notes that link to this note."`
	Related       []string          `json:"related" doc:"Related note titles from frontmatter."`
	Sources       []string          `json:"sources" doc:"Source URLs from frontmatter."`
	Tags          []string          `json:"tags" doc:"Tags from frontmatter."`
	Metadata      map[string]string `json:"metadata,omitempty" doc:"Structured metadata from frontmatter (e.g. GitHub project fields)."`
	Updated       string            `json:"updated" doc:"Last-updated date."`
	Status        string            `json:"status" doc:"Note status: draft, permanent, or archived."`
	DanglingLinks []string          `json:"dangling_links" doc:"[[wikilink]] targets in the body that do not exist."`
}

// SearchKnowledgeInput is the input for the search_knowledge tool.
type SearchKnowledgeInput struct {
	Query           string                 `json:"query" doc:"Required. Case-insensitive search term matched against title, aliases, tags, summary, and body."`
	Tags            util.StrictStringSlice `json:"tags,omitempty" doc:"Optional JSON array of strings of tags to filter by; notes must have ALL listed tags."`
	IncludeArchived bool                   `json:"include_archived,omitempty" doc:"Include archived notes in results (default false)."`
}

// KnowledgeSearchResult is a single search result.
type KnowledgeSearchResult struct {
	Title   string   `json:"title" doc:"Display title."`
	Slug    string   `json:"slug" doc:"Note slug."`
	Summary string   `json:"summary" doc:"One-line summary."`
	Tags    []string `json:"tags" doc:"Tags."`
	Updated string   `json:"updated" doc:"Last-updated date."`
	Status  string   `json:"status" doc:"Note status."`
	Snippet string   `json:"snippet" doc:"First ~200 characters of body or the matching line."`
}

// SearchKnowledgeOutput is the output for the search_knowledge tool.
type SearchKnowledgeOutput struct {
	Results   []KnowledgeSearchResult `json:"results" doc:"Matching notes sorted by title."`
	Truncated string                  `json:"truncated,omitempty" doc:"Truncation notice when results or total snippet bytes exceed caps."`
}

// UpdateKnowledgeInput is the input for the update_knowledge tool.
type UpdateKnowledgeInput struct {
	Name       string                 `json:"name" doc:"Required. Note slug, basename, or alias to update."`
	Content    string                 `json:"content,omitempty" doc:"Replacement markdown body. If empty and append_text is set, append_text is appended instead."`
	AppendText string                 `json:"append_text,omitempty" doc:"Text to append to the existing body (used when content is empty)."`
	Tags       util.StrictStringSlice `json:"tags,omitempty" doc:"Replacement tag list as a JSON array of strings."`
	Sources    util.StrictStringSlice `json:"sources,omitempty" doc:"Replacement source URLs as a JSON array of strings."`
	Confidence string                 `json:"confidence,omitempty" doc:"New confidence level."`
	Aliases    util.StrictStringSlice `json:"aliases,omitempty" doc:"Replacement alias list as a JSON array of strings."`
	Status     string                 `json:"status,omitempty" doc:"New status."`
}

// UpdateKnowledgeOutput is the output for the update_knowledge tool.
type UpdateKnowledgeOutput struct {
	Slug          string   `json:"slug" doc:"Note slug."`
	Path          string   `json:"path" doc:"File path."`
	DanglingLinks []string `json:"dangling_links" doc:"Unresolved [[wikilink]] targets in the updated body."`
	Message       string   `json:"message" doc:"Human-readable status."`
}

// LinkKnowledgeInput is the input for the link_knowledge tool.
type LinkKnowledgeInput struct {
	From  string `json:"from" doc:"Required. Source note slug, basename, or alias."`
	To    string `json:"to" doc:"Required. Target note slug, basename, or alias to link to."`
	Label string `json:"label,omitempty" doc:"Optional display label for the link (defaults to To)."`
}

// LinkKnowledgeOutput is the output for the link_knowledge tool.
type LinkKnowledgeOutput struct {
	Slug     string   `json:"slug" doc:"Source note slug."`
	To       string   `json:"to" doc:"Target note slug."`
	Dangling []string `json:"dangling" doc:"If non-empty, the target does not exist and the link was NOT written."`
	Message  string   `json:"message" doc:"Human-readable status."`
}

// CiteKnowledgeInput is the input for the cite_knowledge tool.
type CiteKnowledgeInput struct {
	Name string `json:"name" doc:"Required. Note slug, basename, or alias to cite."`
}

// CiteKnowledgeOutput is the output for the cite_knowledge tool.
type CiteKnowledgeOutput struct {
	Title    string `json:"title" doc:"Display title."`
	Slug     string `json:"slug" doc:"Note slug."`
	Excerpt  string `json:"excerpt" doc:"First ~200 characters of body."`
	Citation string `json:"citation" doc:"Formatted citation string (anthropic-style footnote)."`
	Source   string `json:"source" doc:"First source URL or 'n/a'."`
	Updated  string `json:"updated" doc:"Last-updated date."`
}

// ListKnowledgeInput is the input for the list_knowledge tool.
type ListKnowledgeInput struct {
	IncludeArchived bool `json:"include_archived,omitempty" doc:"Include archived notes in results (default false)."`
}

// KnowledgeSummary is a lightweight note listing entry.
type KnowledgeSummary struct {
	Title   string   `json:"title" doc:"Display title."`
	Slug    string   `json:"slug" doc:"Note slug."`
	Summary string   `json:"summary" doc:"One-line summary."`
	Tags    []string `json:"tags" doc:"Tags."`
	Updated string   `json:"updated" doc:"Last-updated date."`
	Status  string   `json:"status" doc:"Note status."`
}

// ListKnowledgeOutput is the output for the list_knowledge tool.
type ListKnowledgeOutput struct {
	Notes         []KnowledgeSummary `json:"notes" doc:"Listed notes sorted by title."`
	Total         int                `json:"total" doc:"Total number of notes (excluding archived unless requested)."`
	DanglingTotal int                `json:"dangling_total" doc:"Number of unique unresolved [[wikilink]] targets across all notes."`
}

// LintKnowledgeInput is the input for the lint_knowledge tool.
type LintKnowledgeInput struct{}

// LintKnowledgeOutput is the output for the lint_knowledge tool.
type LintKnowledgeOutput struct {
	Total         int      `json:"total" doc:"Total number of notes."`
	Orphans       []string `json:"orphans" doc:"Slugs of notes with no backlinks and no outlinks."`
	DanglingLinks []string `json:"dangling_links" doc:"Unique unresolved [[wikilink]] targets across all notes."`
	Archived      []string `json:"archived" doc:"Slugs of archived notes."`
	BrokenIndex   bool     `json:"broken_index" doc:"True if index.md is missing or its note count differs from the actual count."`
	Issues        []string `json:"issues" doc:"Additional issues found (e.g. missing titles)."`
}

// ------------------- helpers --------------------------------------------------

// SerializeNote rebuilds Raw from Frontmatter + Body and returns the full
// markdown bytes ready for writing.
func SerializeNote(note *KnowledgeNote) []byte {
	var builder strings.Builder
	builder.WriteString("---\n")
	builder.WriteString(fmt.Sprintf("title: %s\n", quoteYAML(note.Frontmatter.Title)))
	if len(note.Frontmatter.Aliases) > 0 {
		builder.WriteString("aliases:\n")
		for _, a := range note.Frontmatter.Aliases {
			builder.WriteString(fmt.Sprintf("  - %s\n", quoteYAML(a)))
		}
	}
	if len(note.Frontmatter.Tags) > 0 {
		builder.WriteString("tags:\n")
		for _, t := range note.Frontmatter.Tags {
			builder.WriteString(fmt.Sprintf("  - %s\n", quoteYAML(t)))
		}
	}
	builder.WriteString(fmt.Sprintf("created: %s\n", quoteYAML(note.Frontmatter.Created)))
	builder.WriteString(fmt.Sprintf("updated: %s\n", quoteYAML(note.Frontmatter.Updated)))
	if note.Frontmatter.Status != "" {
		builder.WriteString(fmt.Sprintf("status: %s\n", quoteYAML(note.Frontmatter.Status)))
	}
	if note.Frontmatter.Confidence != "" {
		builder.WriteString(fmt.Sprintf("confidence: %s\n", quoteYAML(note.Frontmatter.Confidence)))
	}
	if len(note.Frontmatter.Sources) > 0 {
		builder.WriteString("sources:\n")
		for _, s := range note.Frontmatter.Sources {
			if s.URL != "" {
				builder.WriteString(fmt.Sprintf("  - url: %s\n", quoteYAML(s.URL)))
			}
			if s.Path != "" {
				builder.WriteString(fmt.Sprintf("  - path: %s\n", quoteYAML(s.Path)))
			}
		}
	}
	if note.Frontmatter.Summary != "" {
		builder.WriteString(fmt.Sprintf("summary: %s\n", quoteYAML(note.Frontmatter.Summary)))
	}
	if len(note.Frontmatter.Related) > 0 {
		builder.WriteString("related:\n")
		for _, r := range note.Frontmatter.Related {
			builder.WriteString(fmt.Sprintf("  - %s\n", quoteYAML(r)))
		}
	}
	if len(note.Frontmatter.Metadata) > 0 {
		builder.WriteString("metadata:\n")
		keys := make([]string, 0, len(note.Frontmatter.Metadata))
		for k := range note.Frontmatter.Metadata {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			builder.WriteString(fmt.Sprintf("  %s: %s\n", k, quoteYAML(note.Frontmatter.Metadata[k])))
		}
	}
	builder.WriteString("---\n\n")
	builder.WriteString(note.Body)

	raw := builder.String()
	note.Raw = raw
	return []byte(raw)
}

// quoteYAML returns a YAML double-quoted string, escaping special characters.
func quoteYAML(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	s = strings.ReplaceAll(s, "\n", "\\n")
	return "\"" + s + "\""
}

// ------------------- tool handlers --------------------------------------------

const knowledgeLogEmoji = "📚 [knowledge]"

// CreateKnowledgeTools builds the eight knowledge-base tools and returns them
// as a []tool.Tool slice ready to append to an ADK agent's tool list.
// dir is the knowledge directory path; if empty, "./knowledge" is used.
// Each handler builds a fresh index at call time.
// buildSearchOutput renders scored notes into tool output (snippet per
// note, sanitized). Shared by the BM25/expansion and hybrid paths so both
// surfaces stay identical. Caps max results and max snippet bytes per spec CX-002.
func buildSearchOutput(query string, scored []ScoredKnowledgeNote, opts ...SearchOptions) SearchKnowledgeOutput {
	maxResults := 10
	maxBytes := 2048
	if len(opts) > 0 {
		if opts[0].MaxResults > 0 {
			maxResults = opts[0].MaxResults
		}
		if opts[0].MaxBytes > 0 {
			maxBytes = opts[0].MaxBytes
		}
	}

	var results []KnowledgeSearchResult
	totalBytes := 0
	truncatedCount := 0
	snippetShortened := false

	for i, s := range scored {
		if len(results) >= maxResults {
			truncatedCount = len(scored) - i
			break
		}
		n := s.Note
		snippet := FirstSnippet(n.Body, query)
		snipSan := hctx.SanitizeContextContent(snippet)

		if totalBytes+len(snipSan) > maxBytes {
			avail := maxBytes - totalBytes
			if avail <= 0 {
				truncatedCount = len(scored) - i
				break
			}
			cut := avail
			for cut > 0 && !utf8.RuneStart(snipSan[cut]) {
				cut--
			}
			snipSan = strings.TrimRight(snipSan[:cut], ".,;:!- ") + "..."
			snippetShortened = true
			totalBytes += len(snipSan)

			results = append(results, KnowledgeSearchResult{
				Title:   n.Frontmatter.Title,
				Slug:    n.Slug,
				Summary: n.Frontmatter.Summary,
				Tags:    n.Frontmatter.Tags,
				Updated: n.Frontmatter.Updated,
				Status:  n.Frontmatter.Status,
				Snippet: snipSan,
			})

			truncatedCount = len(scored) - (i + 1)
			break
		}

		totalBytes += len(snipSan)
		results = append(results, KnowledgeSearchResult{
			Title:   n.Frontmatter.Title,
			Slug:    n.Slug,
			Summary: n.Frontmatter.Summary,
			Tags:    n.Frontmatter.Tags,
			Updated: n.Frontmatter.Updated,
			Status:  n.Frontmatter.Status,
			Snippet: snipSan,
		})
	}

	truncMsg := ""
	if truncatedCount > 0 {
		truncMsg = fmt.Sprintf("...[%d more, refine query]", truncatedCount)
	} else if snippetShortened {
		truncMsg = "...[snippet truncated, refine query]"
	}

	return SearchKnowledgeOutput{
		Results:   results,
		Truncated: truncMsg,
	}
}

func CreateKnowledgeTools(log LogFunc, dir string, searchExpansion bool) ([]tool.Tool, error) {
	return CreateKnowledgeToolsWithOptions(log, dir, SearchOptions{Expansion: searchExpansion})
}

// SearchOptions tunes knowledge search behavior. Expansion enables HyDE-lite
// LLM query expansion; Hybrid fuses dense embeddings with BM25 via RRF
// (spec docs/hybrid-retrieval/spec.md HR-005) using EmbedModel for sidecar
// drift detection. Zero value = plain BM25 search, byte-identical to the
// pre-hybrid behavior. EmbedFn (package var, set in setupRunner) must be
// non-nil for the dense branch; otherwise hybrid degrades to BM25.
type SearchOptions struct {
	Expansion  bool
	Hybrid     bool
	EmbedModel string
	MaxResults int
	MaxBytes   int
}

// CreateKnowledgeToolsWithOptions builds the knowledge tools with full
// search options. CreateKnowledgeTools is the expansion-only wrapper.
func CreateKnowledgeToolsWithOptions(log LogFunc, dir string, opts SearchOptions) ([]tool.Tool, error) {
	searchExpansion := opts.Expansion
	var tools []tool.Tool

	// 1. save_knowledge
	saveTool, err := util.NewDocTool(functiontool.Config{
		Name:        "save_knowledge",
		Description: "Save a new knowledge note. The title is slugified into a filename. The note is enriched automatically: the configured summarization model produces structured data (summary, excerpt, tags, aliases, related notes, and metadata) in a strict JSON shape, with deterministic extraction as fallback. Existing notes that are genuinely related are auto-linked under a Related section (related frontmatter plus [[wikilinks]]). If the content or sources reference a GitHub repository (github.com/owner/repo), project metadata (owner, maintainers, stars, language, license) is captured from the GitHub API best-effort and stored in the note frontmatter. [[wikilinks]] in the content are resolved against existing notes; unresolved targets are reported as dangling links.",
	}, func(ctx agent.Context, input SaveKnowledgeInput) (SaveKnowledgeOutput, error) {
		if input.Title == "" {
			return SaveKnowledgeOutput{}, fmt.Errorf("title is required")
		}
		if input.Content == "" {
			return SaveKnowledgeOutput{}, fmt.Errorf("content is required")
		}

		slug := Slugify(input.Title)
		if slug == "note" && input.Title != "note" {
			return SaveKnowledgeOutput{}, fmt.Errorf("title %q produced invalid slug", input.Title)
		}

		// Check if note already exists.
		idx, err := BuildKnowledgeIndex(dir)
		if err != nil {
			return SaveKnowledgeOutput{}, fmt.Errorf("building index: %w", err)
		}
		if _, ok := idx.BySlug[slug]; ok {
			return SaveKnowledgeOutput{}, fmt.Errorf("note %q already exists (use update_knowledge to modify)", slug)
		}

		today := time.Now().Format("2006-01-02")
		status := input.Status
		if status == "" {
			status = "draft"
		}

		// Parse sources from string URLs.
		var sources []KnowledgeSource
		for _, s := range input.Sources {
			sources = append(sources, KnowledgeSource{URL: s})
		}

		note := &KnowledgeNote{
			Slug: slug,
			Path: NotePath(dir, slug),
			Frontmatter: KnowledgeFrontmatter{
				Title:      input.Title,
				Aliases:    []string(input.Aliases),
				Tags:       []string(input.Tags),
				Created:    today,
				Updated:    today,
				Status:     status,
				Confidence: input.Confidence,
				Sources:    sources,
			},
			Body: input.Content,
		}

		// Enrich the note before persisting. Primary path: the configured
		// summarization model produces structured data (summary, excerpt,
		// tags, aliases, related, metadata) in a strict JSON shape.
		// Deterministic extraction fills gaps and is the full fallback when
		// no model is available or the call fails. GitHub repository facts
		// are refreshed from the GitHub API when a repo is referenced
		// (authoritative override of model-provided github_* values).
		if input.Summary != "" {
			note.Frontmatter.Summary = input.Summary
		} else {
			note.Frontmatter.Summary = deriveSummary(input.Content, input.Title)
		}
		excerpt := deriveExcerpt(input.Content)

		var modelRelated []string
		if enr := modelEnrichKnowledge(input.Title, input.Content, []string(input.Tags), idx); enr != nil {
			if input.Summary == "" && enr.Summary != "" {
				note.Frontmatter.Summary = enr.Summary
			}
			if enr.Excerpt != "" {
				excerpt = enr.Excerpt
			}
			if len(input.Tags) == 0 && len(enr.Tags) > 0 {
				note.Frontmatter.Tags = dedupeStrings(enr.Tags)
			}
			if len(input.Aliases) == 0 && len(enr.Aliases) > 0 {
				note.Frontmatter.Aliases = dedupeStrings(enr.Aliases)
			}
			note.Frontmatter.Metadata = enr.Metadata
			modelRelated = enr.Related
		}

		// GitHub API ground truth for repository metadata (best-effort).
		if meta := enrichGitHubMetadata(input.Content, []string(input.Sources)); meta != nil {
			if note.Frontmatter.Metadata == nil {
				note.Frontmatter.Metadata = meta
			} else {
				for k, v := range meta {
					note.Frontmatter.Metadata[k] = v
				}
			}
		}

		// Related links: resolve model-selected slugs; keyword discovery is
		// the fallback when the model produced none.
		related := resolveRelated(idx, note, modelRelated)
		var relatedSlugs []string
		for _, r := range related {
			note.Frontmatter.Related = appendUnique(note.Frontmatter.Related, r.Frontmatter.Title)
			relatedSlugs = append(relatedSlugs, r.Slug)
		}
		note.Body = appendRelatedSection(note.Body, related)
		SerializeNote(note)

		if err := SaveNote(dir, note); err != nil {
			return SaveKnowledgeOutput{}, fmt.Errorf("saving note: %w", err)
		}

		// Resolve dangling links from the saved note.
		outlinks := ExtractWikilinks(note.Body)
		var dangling []string
		for _, target := range outlinks {
			if _, ok := ResolveTarget(idx, target); !ok {
				dangling = append(dangling, target)
			}
		}

		// Rebuild index and update index/log.
		if newIdx, err := BuildKnowledgeIndex(dir); err == nil {
			_ = UpdateIndexFile(dir, newIdx)
		}
		_ = AppendLog(dir, "save", input.Title)
		InvalidateKnowledgeCache(dir)

		log(fmt.Sprintf("%s saved note %q", knowledgeLogEmoji, slug))

		return SaveKnowledgeOutput{
			Slug:          slug,
			Path:          note.Path,
			Summary:       note.Frontmatter.Summary,
			Excerpt:       excerpt,
			Related:       relatedSlugs,
			Metadata:      note.Frontmatter.Metadata,
			DanglingLinks: dangling,
			Message:       fmt.Sprintf("Note %q saved successfully.", slug),
		}, nil
	})
	if err != nil {
		return nil, err
	}
	tools = append(tools, saveTool)

	// 2. recall_knowledge
	recallTool, err := util.NewDocTool(functiontool.Config{
		Name:        "recall_knowledge",
		Description: "Recall a knowledge note by slug, basename, or alias. Returns full body, backlinks, related notes, and any dangling [[wikilinks]] in the note body.",
	}, func(ctx agent.Context, input RecallKnowledgeInput) (out RecallKnowledgeOutput, err error) {
		_, span := tracing.StartRetrieval(ctx)
		defer func() {
			n := 0
			if err == nil {
				n = 1
			}
			tracing.EndRetrieval(span, err, n)
		}()
		if input.Name == "" {
			return RecallKnowledgeOutput{}, fmt.Errorf("name is required")
		}

		idx, err := BuildKnowledgeIndex(dir)
		if err != nil {
			return RecallKnowledgeOutput{}, fmt.Errorf("building index: %w", err)
		}

		note, ok := ResolveTarget(idx, input.Name)
		if !ok {
			return RecallKnowledgeOutput{}, fmt.Errorf("note %q not found", input.Name)
		}

		// Dangling links from note body.
		outlinks := ExtractWikilinks(note.Body)
		var dangling []string
		for _, target := range outlinks {
			if _, ok := ResolveTarget(idx, target); !ok {
				dangling = append(dangling, target)
			}
		}

		// Source URLs.
		var sourceURLs []string
		for _, s := range note.Frontmatter.Sources {
			if s.URL != "" {
				sourceURLs = append(sourceURLs, s.URL)
			}
		}

		return RecallKnowledgeOutput{
			Title:         note.Frontmatter.Title,
			Slug:          note.Slug,
			Content:       hctx.SanitizeContextContent(note.Body),
			Summary:       note.Frontmatter.Summary,
			Backlinks:     idx.Backlinks[note.Slug],
			Related:       note.Frontmatter.Related,
			Sources:       sourceURLs,
			Tags:          note.Frontmatter.Tags,
			Metadata:      note.Frontmatter.Metadata,
			Updated:       note.Frontmatter.Updated,
			Status:        note.Frontmatter.Status,
			DanglingLinks: dangling,
		}, nil
	})
	if err != nil {
		return nil, err
	}
	tools = append(tools, recallTool)

	// 3. search_knowledge
	searchTool, err := util.NewDocTool(functiontool.Config{
		Name:        "search_knowledge",
		Description: "Search knowledge notes by case-insensitive substring over title, aliases, tags, summary, and body, ranked by relevance (BM25; title matches outrank body matches). Optional tag filter requires ALL tags to match. When search_expansion is enabled in config, the query is expanded via the summarization model into alternative phrasings (HyDE-lite) and results are fused. When hybrid_search is enabled with an embedding model, dense vector similarity fuses with BM25 via Reciprocal Rank Fusion so paraphrase queries recall notes with no token overlap.",
	}, func(ctx agent.Context, input SearchKnowledgeInput) (out SearchKnowledgeOutput, err error) {
		_, span := tracing.StartRetrieval(ctx)
		defer func() { tracing.EndRetrieval(span, err, len(out.Results)) }()
		if input.Query == "" {
			return SearchKnowledgeOutput{}, fmt.Errorf("query is required")
		}

		idx, err := GetKnowledgeIndex(dir)
		if err != nil {
			return SearchKnowledgeOutput{}, fmt.Errorf("building index: %w", err)
		}

		// Hybrid path: BM25 + dense fused via RRF (degrades to BM25 when
		// embeddings are unavailable). The expansion path below stays
		// BM25-only per phase: expansion phrasings are not embedded.
		var scored []ScoredKnowledgeNote
		if opts.Hybrid {
			scored = HybridSearch(ctx, log, dir, idx, input.Query, []string(input.Tags), input.IncludeArchived, true, opts.EmbedModel)
			return buildSearchOutput(input.Query, scored, opts), nil
		}

		// Collect the scored result sets for each query phrasing. Without
		// expansion (default) this is a single phrasing - the raw query -
		// so behavior is byte-identical to plain substring search, just
		// relevance-ordered.
		var sets [][]ScoredKnowledgeNote
		phrasings := []string{input.Query}
		if searchExpansion {
			phrasings = ExpandSearchQuery(ctx, input.Query)
		}
		for _, phrasing := range phrasings {
			set := SearchKnowledgeScored(idx, phrasing, []string(input.Tags), input.IncludeArchived)
			if len(set) > 0 {
				sets = append(sets, set)
			}
		}

		switch {
		case len(sets) == 0:
			scored = nil // no matches
		case len(sets) == 1:
			scored = sets[0]
		default:
			scored = fuseRRF(sets)
		}

		return buildSearchOutput(input.Query, scored, opts), nil
	})
	if err != nil {
		return nil, err
	}
	tools = append(tools, searchTool)

	// 4. update_knowledge
	updateTool, err := util.NewDocTool(functiontool.Config{
		Name:        "update_knowledge",
		Description: "Update an existing knowledge note. Replaces body and/or frontmatter fields. If content is empty and append_text is set, append_text is appended to the existing body.",
	}, func(ctx agent.Context, input UpdateKnowledgeInput) (UpdateKnowledgeOutput, error) {
		if input.Name == "" {
			return UpdateKnowledgeOutput{}, fmt.Errorf("name is required")
		}

		idx, err := BuildKnowledgeIndex(dir)
		if err != nil {
			return UpdateKnowledgeOutput{}, fmt.Errorf("building index: %w", err)
		}

		note, ok := ResolveTarget(idx, input.Name)
		if !ok {
			return UpdateKnowledgeOutput{}, fmt.Errorf("note %q not found", input.Name)
		}

		today := time.Now().Format("2006-01-02")
		note.Frontmatter.Updated = today

		if input.Content != "" {
			note.Body = input.Content
		} else if input.AppendText != "" {
			note.Body += "\n" + input.AppendText
		}
		if input.Tags != nil {
			note.Frontmatter.Tags = []string(input.Tags)
		}
		if input.Confidence != "" {
			note.Frontmatter.Confidence = input.Confidence
		}
		if input.Aliases != nil {
			note.Frontmatter.Aliases = []string(input.Aliases)
		}
		if input.Status != "" {
			note.Frontmatter.Status = input.Status
		}
		if input.Sources != nil {
			var sources []KnowledgeSource
			for _, s := range input.Sources {
				sources = append(sources, KnowledgeSource{URL: s})
			}
			note.Frontmatter.Sources = sources
		}

		SerializeNote(note)

		if err := UpdateNote(dir, note); err != nil {
			return UpdateKnowledgeOutput{}, fmt.Errorf("updating note: %w", err)
		}

		// Resolve dangling links.
		outlinks := ExtractWikilinks(note.Body)
		var dangling []string
		for _, target := range outlinks {
			if _, ok := ResolveTarget(idx, target); !ok {
				dangling = append(dangling, target)
			}
		}

		if newIdx, err := BuildKnowledgeIndex(dir); err == nil {
			_ = UpdateIndexFile(dir, newIdx)
		}
		_ = AppendLog(dir, "update", note.Frontmatter.Title)
		InvalidateKnowledgeCache(dir)

		log(fmt.Sprintf("%s updated note %q", knowledgeLogEmoji, note.Slug))

		return UpdateKnowledgeOutput{
			Slug:          note.Slug,
			Path:          note.Path,
			DanglingLinks: dangling,
			Message:       fmt.Sprintf("Note %q updated successfully.", note.Slug),
		}, nil
	})
	if err != nil {
		return nil, err
	}
	tools = append(tools, updateTool)

	// 5. link_knowledge
	linkTool, err := util.NewDocTool(functiontool.Config{
		Name:        "link_knowledge",
		Description: "Link two knowledge notes by adding a [[wikilink]] from one to the other. If the target does not exist, the link is NOT written and the target is reported as dangling.",
	}, func(ctx agent.Context, input LinkKnowledgeInput) (LinkKnowledgeOutput, error) {
		if input.From == "" || input.To == "" {
			return LinkKnowledgeOutput{}, fmt.Errorf("from and to are required")
		}

		idx, err := BuildKnowledgeIndex(dir)
		if err != nil {
			return LinkKnowledgeOutput{}, fmt.Errorf("building index: %w", err)
		}

		fromNote, ok := ResolveTarget(idx, input.From)
		if !ok {
			return LinkKnowledgeOutput{}, fmt.Errorf("source note %q not found", input.From)
		}

		// Resolve target.
		targetNote, targetOK := ResolveTarget(idx, input.To)
		if !targetOK {
			return LinkKnowledgeOutput{
				Slug:     fromNote.Slug,
				To:       input.To,
				Dangling: []string{input.To},
				Message:  "target does not exist - ask the user whether to create it",
			}, nil
		}

		label := input.Label
		if label == "" {
			label = targetNote.Frontmatter.Title
		}
		// Link by slug (the resolvable identifier), with the title as label.
		linkLine := fmt.Sprintf("- [[%s|%s]]", targetNote.Slug, label)

		// Check if already linked.
		if strings.Contains(fromNote.Body, "[["+targetNote.Slug) ||
			strings.Contains(fromNote.Body, "[["+targetNote.Frontmatter.Title) {
			return LinkKnowledgeOutput{
				Slug:    fromNote.Slug,
				To:      targetNote.Slug,
				Message: "link already exists",
			}, nil
		}

		// Append link under "## Related" section if present, otherwise create it.
		if strings.Contains(fromNote.Body, "## Related") {
			fromNote.Body = AppendAfterSection(fromNote.Body, "## Related", linkLine)
		} else {
			fromNote.Body += "\n\n## Related\n\n" + linkLine + "\n"
		}

		today := time.Now().Format("2006-01-02")
		fromNote.Frontmatter.Updated = today
		SerializeNote(fromNote)

		if err := UpdateNote(dir, fromNote); err != nil {
			return LinkKnowledgeOutput{}, fmt.Errorf("updating note: %w", err)
		}

		if newIdx, err := BuildKnowledgeIndex(dir); err == nil {
			_ = UpdateIndexFile(dir, newIdx)
		}
		_ = AppendLog(dir, "link", fromNote.Frontmatter.Title)
		InvalidateKnowledgeCache(dir)

		log(fmt.Sprintf("%s linked %q -> %q", knowledgeLogEmoji, fromNote.Slug, targetNote.Slug))

		return LinkKnowledgeOutput{
			Slug:    fromNote.Slug,
			To:      targetNote.Slug,
			Message: fmt.Sprintf("Linked %q to %q.", fromNote.Slug, targetNote.Slug),
		}, nil
	})
	if err != nil {
		return nil, err
	}
	tools = append(tools, linkTool)

	// 6. cite_knowledge
	citeTool, err := util.NewDocTool(functiontool.Config{
		Name:        "cite_knowledge",
		Description: "Generate an anthropic-style footnote citation for a knowledge note.",
	}, func(ctx agent.Context, input CiteKnowledgeInput) (CiteKnowledgeOutput, error) {
		if input.Name == "" {
			return CiteKnowledgeOutput{}, fmt.Errorf("name is required")
		}

		idx, err := BuildKnowledgeIndex(dir)
		if err != nil {
			return CiteKnowledgeOutput{}, fmt.Errorf("building index: %w", err)
		}

		note, ok := ResolveTarget(idx, input.Name)
		if !ok {
			return CiteKnowledgeOutput{}, fmt.Errorf("note %q not found", input.Name)
		}

		source := "n/a"
		for _, s := range note.Frontmatter.Sources {
			if s.URL != "" {
				source = s.URL
				break
			}
		}

		accessed := time.Now().Format("2006-01-02")
		citation := fmt.Sprintf("[1] %s (%s.md), source: %s, accessed %s",
			note.Frontmatter.Title, note.Slug, source, accessed)

		excerpt := note.Body
		if len(excerpt) > 200 {
			excerpt = excerpt[:200]
		}

		return CiteKnowledgeOutput{
			Title:    note.Frontmatter.Title,
			Slug:     note.Slug,
			Excerpt:  hctx.WrapUntrustedData(excerpt),
			Citation: hctx.WrapUntrustedData(citation),
			Source:   source,
			Updated:  note.Frontmatter.Updated,
		}, nil
	})
	if err != nil {
		return nil, err
	}
	tools = append(tools, citeTool)

	// 7. list_knowledge
	listTool, err := util.NewDocTool(functiontool.Config{
		Name:        "list_knowledge",
		Description: "List all knowledge notes sorted by title, with a summary of dangling links across all notes.",
	}, func(ctx agent.Context, input ListKnowledgeInput) (ListKnowledgeOutput, error) {
		idx, err := BuildKnowledgeIndex(dir)
		if err != nil {
			return ListKnowledgeOutput{}, fmt.Errorf("building index: %w", err)
		}

		// Collect notes sorted by title.
		var allNotes []*KnowledgeNote
		for _, n := range idx.BySlug {
			allNotes = append(allNotes, n)
		}
		for i := 0; i < len(allNotes); i++ {
			for j := i + 1; j < len(allNotes); j++ {
				if allNotes[i].Frontmatter.Title > allNotes[j].Frontmatter.Title {
					allNotes[i], allNotes[j] = allNotes[j], allNotes[i]
				}
			}
		}

		var summaries []KnowledgeSummary
		total := 0
		for _, n := range allNotes {
			if !input.IncludeArchived && n.Frontmatter.Status == "archived" {
				continue
			}
			total++
			summaries = append(summaries, KnowledgeSummary{
				Title:   n.Frontmatter.Title,
				Slug:    n.Slug,
				Summary: hctx.WrapUntrustedData(n.Frontmatter.Summary),
				Tags:    n.Frontmatter.Tags,
				Updated: n.Frontmatter.Updated,
				Status:  n.Frontmatter.Status,
			})
		}

		return ListKnowledgeOutput{
			Notes:         summaries,
			Total:         total,
			DanglingTotal: len(idx.Dangling),
		}, nil
	})
	if err != nil {
		return nil, err
	}
	tools = append(tools, listTool)

	// 8. lint_knowledge
	lintTool, err := util.NewDocTool(functiontool.Config{
		Name:        "lint_knowledge",
		Description: "Health check for the knowledge base. Reports orphan notes (no backlinks AND no outlinks), dangling links, archived notes, and index file integrity.",
	}, func(ctx agent.Context, input LintKnowledgeInput) (LintKnowledgeOutput, error) {
		idx, err := BuildKnowledgeIndex(dir)
		if err != nil {
			return LintKnowledgeOutput{}, fmt.Errorf("building index: %w", err)
		}

		var orphans []string
		for slug, note := range idx.BySlug {
			outlinks := ExtractWikilinks(note.Body)
			backlinks := idx.Backlinks[slug]
			if len(backlinks) == 0 && len(outlinks) == 0 {
				orphans = append(orphans, slug)
			}
		}

		var danglingTargets []string
		for target := range idx.Dangling {
			danglingTargets = append(danglingTargets, target)
		}
		// Sort for determinism.
		for i := 0; i < len(danglingTargets); i++ {
			for j := i + 1; j < len(danglingTargets); j++ {
				if danglingTargets[i] > danglingTargets[j] {
					danglingTargets[i], danglingTargets[j] = danglingTargets[j], danglingTargets[i]
				}
			}
		}

		var archived []string
		var issues []string
		for slug, note := range idx.BySlug {
			if note.Frontmatter.Status == "archived" {
				archived = append(archived, slug)
			}
			if note.Frontmatter.Title == "" {
				issues = append(issues, fmt.Sprintf("%s: missing title", slug))
			}
		}

		// Check broken index.
		resolvedDir := KnowledgeDir(dir)
		brokenIndex := false
		indexPath := filepath.Join(resolvedDir, "index.md")
		if _, statErr := os.Stat(indexPath); os.IsNotExist(statErr) {
			brokenIndex = true
			issues = append(issues, "index.md is missing, run any knowledge mutation to regenerate it")
		}

		return LintKnowledgeOutput{
			Total:         len(idx.BySlug),
			Orphans:       orphans,
			DanglingLinks: danglingTargets,
			Archived:      archived,
			BrokenIndex:   brokenIndex,
			Issues:        issues,
		}, nil
	})
	if err != nil {
		return nil, err
	}
	tools = append(tools, lintTool)

	return tools, nil
}

// ------------------- snippet helper ------------------------------------------

// snippetWindow is the target length of a query-aware snippet.
const snippetWindow = 200

// FirstSnippet returns a query-aware snippet of body (plan Phase 3d-3):
// when the raw query appears in the body, the snippet is centered on the
// first match (context on both sides, up to ~200 chars). When the query is
// not in the body (it may have matched the title/tags/etc.), it falls back
// to the line containing the first query token, then to the first ~200
// chars of the body.
func FirstSnippet(body, query string) string {
	lower := strings.ToLower(body)
	lq := strings.ToLower(query)

	if lq != "" {
		if idx := strings.Index(lower, lq); idx >= 0 {
			return centerSnippet(body, idx, len(query), snippetWindow)
		}
		// No full-query hit in the body: fall back to the first token.
		if tokens := hctx.Tokenize(query); len(tokens) > 0 {
			if tidx := strings.Index(lower, tokens[0]); tidx >= 0 {
				return centerSnippet(body, tidx, len(tokens[0]), snippetWindow)
			}
		}
		// Old behavior: the first line containing the raw query.
		lines := strings.Split(body, "\n")
		for _, line := range lines {
			if strings.Contains(strings.ToLower(line), lq) {
				if len(line) > snippetWindow {
					return line[:snippetWindow]
				}
				return line
			}
		}
	}
	// Fall back to first 200 chars of body.
	if len(body) > snippetWindow {
		return body[:snippetWindow]
	}
	return body
}

// centerSnippet extracts a window of roughly snippetWindow runes centered on
// the match at [start, start+matchLen), trimming to word boundaries with
// ellipses when the window is clipped.
func centerSnippet(body string, start, matchLen, window int) string {
	total := len(body)
	half := window / 2
	from := start - half
	if from < 0 {
		from = 0
	}
	to := from + window
	if to > total {
		to = total
		from = to - window
		if from < 0 {
			from = 0
		}
	}
	// Snap to word boundaries so the snippet does not start/end mid-word.
	for from > 0 && body[from-1] != ' ' && body[from-1] != '\n' {
		from++
	}
	for to < total && body[to] != ' ' && body[to] != '\n' {
		to++
	}
	snip := body[from:to]
	if from > 0 {
		snip = "..." + snip
	}
	if to < total {
		snip = snip + "..."
	}
	return snip
}

// AppendAfterSection appends text after a section header in the body.
func AppendAfterSection(body, section, text string) string {
	lines := strings.Split(body, "\n")
	var result []string
	inserted := false
	for i := 0; i < len(lines); i++ {
		result = append(result, lines[i])
		if strings.TrimSpace(lines[i]) == section && !inserted {
			result = append(result, text)
			inserted = true
		}
	}
	return strings.Join(result, "\n")
}

// appendUnique appends v to list when it is not already present.
func appendUnique(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

// appendRelatedSection appends [[wikilinks]] to related notes under a
// "## Related" heading, skipping notes already linked in the body. Returns
// the body unchanged when there is nothing to add.
func appendRelatedSection(body string, related []*KnowledgeNote) string {
	var links []string
	for _, r := range related {
		if strings.Contains(body, "[["+r.Slug) ||
			strings.Contains(body, "[["+r.Frontmatter.Title) {
			continue
		}
		links = append(links, fmt.Sprintf("- [[%s|%s]]", r.Slug, r.Frontmatter.Title))
	}
	if len(links) == 0 {
		return body
	}
	section := strings.Join(links, "\n")
	if strings.Contains(body, "## Related") {
		return AppendAfterSection(body, "## Related", section)
	}
	return body + "\n\n## Related\n\n" + section + "\n"
}
