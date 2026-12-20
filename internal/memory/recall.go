package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"tangbao/internal/indexdb"
	"tangbao/internal/sessionlog"
)

type Scope string

const (
	ScopeCurrentCompanion Scope = "current_companion"
	ScopeAll          Scope = "all"
)

type RecallRequest struct {
	Keyword  string `json:"keyword,omitempty"`
	Scope    Scope  `json:"scope,omitempty"`
	MsgRange []int  `json:"msg_range,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	Offset   int    `json:"offset,omitempty"`
}

type RecallResult struct {
	Topics   []indexdb.Hit `json:"topics,omitempty"`
	Messages []indexdb.Hit `json:"messages,omitempty"`
	Replay   string        `json:"replay,omitempty"`
}

// Recall searches live Markdown and session logs using the FTS5 index.
// Range requests return original JSONL bytes for 1-based inclusive message
// ordinals in the current session, independent of the keyword index.
func (s *Session) Recall(ctx context.Context, request RecallRequest) (RecallResult, error) {
	if request.Scope == "" {
		request.Scope = ScopeCurrentCompanion
	}
	if request.Scope != ScopeCurrentCompanion && request.Scope != ScopeAll {
		return RecallResult{}, fmt.Errorf("unknown recall scope %q", request.Scope)
	}
	keyword := strings.TrimSpace(request.Keyword)
	if request.MsgRange != nil {
		if keyword != "" || request.Scope != ScopeCurrentCompanion || request.Offset != 0 || request.Limit != 0 {
			return RecallResult{}, errors.New("msg_range only supports replay in the current session")
		}
		if len(request.MsgRange) != 2 || request.MsgRange[0] < 1 || request.MsgRange[1] < request.MsgRange[0] {
			return RecallResult{}, errors.New("msg_range requires two ascending positive message ordinals")
		}
		e := s.engine
		e.mu.RLock()
		defer e.mu.RUnlock()
		return s.replay(ctx, request.MsgRange[0], request.MsgRange[1])
	}
	if keyword == "" {
		return RecallResult{}, errors.New("recall requires a keyword or msg_range")
	}
	if request.Offset < 0 || request.Limit < 0 {
		return RecallResult{}, errors.New("recall offset and limit must be nonnegative")
	}
	if request.Limit == 0 {
		request.Limit = 20
	}
	request.Limit = min(request.Limit, indexdb.MaxPageSize)

	e := s.engine
	if e.index == nil {
		return RecallResult{}, errors.New("keyword recall requires a search index")
	}
	companion := s.companion
	if request.Scope == ScopeAll {
		companion = ""
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	if err := e.syncIndexForScope(ctx, companion); err != nil {
		return RecallResult{}, err
	}
	topicScope := indexdb.Scope{CompanionID: companion, IncludeShared: companion != ""}
	topics, err := e.index.SearchTopics(ctx, keyword, request.Limit, request.Offset, topicScope)
	if err != nil {
		return RecallResult{}, err
	}
	messages, err := e.index.SearchMessages(ctx, keyword, request.Limit, request.Offset, indexdb.Scope{CompanionID: companion})
	if err != nil {
		return RecallResult{}, err
	}
	return RecallResult{Topics: topics, Messages: messages}, nil
}

func (s *Session) replay(ctx context.Context, first, last int) (RecallResult, error) {
	if err := ctx.Err(); err != nil {
		return RecallResult{}, err
	}
	if s.logName == "" {
		return RecallResult{}, errors.New("current session log is required")
	}
	path, err := s.engine.confinedPath(s.logName)
	if err != nil {
		return RecallResult{}, err
	}
	var replay strings.Builder
	var ordinal int
	_, err = sessionlog.Visit(path, func(record sessionlog.Record) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		ordinal++
		if ordinal >= first {
			replay.Write(record.Line)
		}
		if ordinal == last {
			return io.EOF
		}
		return nil
	})
	if err != nil && !errors.Is(err, io.EOF) {
		return RecallResult{}, err
	}
	if ordinal < last {
		return RecallResult{}, fmt.Errorf("msg_range ends at %d, but the current log has %d messages", last, ordinal)
	}
	return RecallResult{Replay: replay.String()}, nil
}

// syncIndexForScope coalesces concurrent index refreshes for the same scope
// and serializes incremental index updates under indexMu without holding an
// exclusive lock on Engine.mu.
func (e *Engine) syncIndexForScope(ctx context.Context, companion string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for {
		e.syncMu.Lock()
		if call, ok := e.syncCalls[companion]; ok {
			e.syncMu.Unlock()
			select {
			case <-call.done:
				if call.err == nil {
					return nil
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		call := &recallSyncCall{done: make(chan struct{})}
		e.syncCalls[companion] = call
		e.syncMu.Unlock()

		var err error
		func() {
			defer func() {
				call.err = err
				e.syncMu.Lock()
				delete(e.syncCalls, companion)
				close(call.done)
				e.syncMu.Unlock()
			}()
			e.indexMu.Lock()
			defer e.indexMu.Unlock()
			var names []string
			names, err = e.memoryFiles(companion, false)
			if err != nil {
				return
			}
			if err = e.pruneDeletedTopics(ctx, companion, names); err != nil {
				return
			}
			err = e.updateIndexFiles(ctx, names)
		}()
		return err
	}
}

// Refresh changed files before a search so direct Markdown edits and new log
// entries become visible.
func (e *Engine) updateIndex(ctx context.Context, names []string) (map[string]struct{}, error) {
	return nil, e.updateIndexFiles(ctx, names)
}

func (e *Engine) updateIndexFiles(ctx context.Context, names []string) error {
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := e.root.Stat(name)
		if errors.Is(err, os.ErrNotExist) {
			delete(e.indexed, name)
			if filepath.Ext(name) == ".md" {
				if path, pathErr := e.confinedPath(name); pathErr == nil {
					if rmErr := e.index.RemoveTopic(ctx, path); rmErr != nil {
						return rmErr
					}
				}
			}
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("invalid memory file %q", name)
		}
		old := e.indexed[name]
		if old != nil && old.Size() == info.Size() && old.ModTime().Equal(info.ModTime()) && os.SameFile(old, info) {
			continue
		}
		path, err := e.confinedPath(name)
		if err != nil {
			return err
		}
		upsert := e.index.UpsertTopic
		if filepath.Ext(name) == ".jsonl" {
			upsert = e.index.UpsertMessages
		}
		if err := upsert(ctx, path); err != nil {
			return err
		}
		e.indexed[name] = info
	}
	return nil
}

func (e *Engine) pruneDeletedTopics(ctx context.Context, companion string, names []string) error {
	present := make(map[string]struct{}, len(names))
	for _, name := range names {
		present[name] = struct{}{}
	}
	companionPrefix := ""
	if companion != "" {
		companionPrefix = filepath.Join("companions", companion) + string(filepath.Separator)
	}
	for name := range e.indexed {
		if _, ok := present[name]; ok {
			continue
		}
		if companion != "" && name != userFile && !strings.HasPrefix(name, companionPrefix) {
			continue
		}
		delete(e.indexed, name)
		if filepath.Ext(name) == ".md" {
			if path, err := e.confinedPath(name); err == nil {
				if err := e.index.RemoveTopic(ctx, path); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (e *Engine) companionSlugs() ([]string, error) {
	entries, err := e.directory("companions")
	if err != nil {
		return nil, err
	}
	var slugs []string
	for _, entry := range entries {
		if entry.IsDir() && validSlug(entry.Name()) {
			slugs = append(slugs, entry.Name())
		}
	}
	return slugs, nil
}

func (e *Engine) directory(name string) ([]fs.DirEntry, error) {
	if _, err := e.confinedPath(name); err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(e.root.FS(), filepath.ToSlash(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return entries, err
}

// memoryFiles enumerates only the recognized text files. A single-Companion
// archive is private to that Companion. Both search scopes include USER.md.
func (e *Engine) memoryFiles(companion string, archive bool) ([]string, error) {
	var paths []string
	if !archive || companion == "" {
		paths = append(paths, userFile)
	}
	slugs := []string{companion}
	if companion == "" {
		var err error
		slugs, err = e.companionSlugs()
		if err != nil {
			return nil, err
		}
	}
	for _, slug := range slugs {
		dir := filepath.Join("companions", slug)
		entries, err := e.directory(dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.Type().IsRegular() && (name == "persona.md" || name == "MEMORY.md" || (archive && name == "journal.jsonl")) {
				paths = append(paths, filepath.Join(dir, name))
			}
		}
		for _, kind := range []struct {
			dir         string
			extension   string
			allowEpochs bool
			onlyEpochs  bool
		}{
			{dir: "topics", extension: ".md", allowEpochs: false},
			{dir: ".epochs", extension: ".md", allowEpochs: true, onlyEpochs: true},
			{dir: "sessions", extension: ".jsonl"},
		} {
			folder := filepath.Join(dir, kind.dir)
			entries, err := e.directory(folder)
			if err != nil {
				return nil, err
			}
			for _, entry := range entries {
				name := entry.Name()
				if !entry.Type().IsRegular() || !validFilename(name, kind.extension) {
					continue
				}
				if kind.extension == ".md" {
					epoch := isEpochFile(name)
					if kind.onlyEpochs && !epoch {
						continue
					}
					if !kind.allowEpochs && epoch {
						continue
					}
				}
				paths = append(paths, filepath.Join(folder, name))
			}
		}
	}
	return paths, nil
}

// AutoRecallOptions configures per-turn dynamic memory recall for L4 injection.
type AutoRecallOptions struct {
	MaxRunes      int      // Maximum total runes in ContextText (default 1800)
	MaxItems      int      // Maximum recalled items (default 4)
	ExcludeTexts  []string // Already-visible texts (L1 memory, recent turns) to avoid re-injecting
	IncludeEpochs bool     // Whether to consider hidden .epochs/ summaries as lower-salience fallback
}

// RecalledItem is a single topic or epoch memory selected by AutoRecall.
type RecalledItem struct {
	Path    string  `json:"path"`
	Slug    string  `json:"slug"`
	Title   string  `json:"title"`
	Score   float64 `json:"score"`
	Snippet string  `json:"snippet"`
	IsEpoch bool    `json:"isEpoch,omitempty"`
}

// AutoRecallResult holds the scored items and formatted L4 dynamic context block.
type AutoRecallResult struct {
	Items       []RecalledItem `json:"items,omitempty"`
	ContextText string         `json:"contextText,omitempty"`
}

// AutoRecall scores the current Companion's topic files (and optionally archived epochs)
// against query by relevance, recency, and salience, deduplicating against already
// visible texts and enforcing a strict rune budget for L4 prompt injection.
func (s *Session) AutoRecall(ctx context.Context, query string, opts AutoRecallOptions) (AutoRecallResult, error) {
	if err := ctx.Err(); err != nil {
		return AutoRecallResult{}, err
	}
	terms := extractRecallTerms(query)
	if len(terms) == 0 {
		return AutoRecallResult{}, nil
	}
	maxRunes := opts.MaxRunes
	if maxRunes <= 0 {
		maxRunes = 1800
	}
	maxItems := opts.MaxItems
	if maxItems <= 0 {
		maxItems = 4
	}

	e := s.engine
	e.mu.RLock()
	defer e.mu.RUnlock()

	type candidate struct {
		item    RecalledItem
		modTime time.Time
	}

	normalizedExcludes := make([]string, 0, len(opts.ExcludeTexts))
	for _, ex := range opts.ExcludeTexts {
		if norm := normalizeMemoryText(ex); norm != "" {
			normalizedExcludes = append(normalizedExcludes, norm)
		}
	}

	now := time.Now().UTC()
	var candidates []candidate

	scanDir := func(sub string, isEpoch bool) error {
		folder := s.path(sub)
		entries, err := e.directory(folder)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			if !entry.Type().IsRegular() || !validFilename(name, ".md") {
				continue
			}
			epoch := isEpochFile(name)
			if isEpoch && !epoch {
				continue
			}
			if !isEpoch && epoch {
				continue
			}
			rel := filepath.Join(folder, name)
			info, err := e.root.Stat(rel)
			if err != nil {
				continue
			}
			raw, err := e.readText(rel)
			if err != nil || len(bytes.TrimSpace(raw)) == 0 {
				continue
			}
			body := string(raw)
			slug := strings.TrimSuffix(name, ".md")
			title := extractMarkdownTitle(body, slug)
			if isEpoch {
				title = formatEpochDisplayTitle(body, info.ModTime())
			} else {
				title = truncateRunes(title, 28)
			}
			relScore := scoreRecallMatch(terms, slug, title, body)
			if relScore <= 0 {
				continue
			}
			score := relScore + recencyBonus(now, info.ModTime())
			if !isEpoch {
				score += 0.20
			}
			perItemBudget := max(240, min(600, maxRunes/max(1, min(maxItems, 3))))
			snippet := extractBestSnippet(body, terms, perItemBudget)
			if snippet == "" || isSnippetAlreadyVisible(snippet, normalizedExcludes) {
				continue
			}
			candidates = append(candidates, candidate{
				item: RecalledItem{
					Path:    filepath.ToSlash(rel),
					Slug:    slug,
					Title:   title,
					Score:   score,
					Snippet: snippet,
					IsEpoch: isEpoch,
				},
				modTime: info.ModTime(),
			})
		}
		return nil
	}

	if err := scanDir("topics", false); err != nil {
		return AutoRecallResult{}, err
	}
	if opts.IncludeEpochs {
		if err := scanDir(".epochs", true); err != nil {
			return AutoRecallResult{}, err
		}
	}
	if len(candidates) == 0 {
		return AutoRecallResult{}, nil
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].item.Score != candidates[j].item.Score {
			return candidates[i].item.Score > candidates[j].item.Score
		}
		if !candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].modTime.After(candidates[j].modTime)
		}
		return candidates[i].item.Slug < candidates[j].item.Slug
	})

	const header = "[Recalled Memory — relevant notes auto-retrieved for this turn]"
	usedRunes := utf8.RuneCountInString(header)
	var b strings.Builder
	b.WriteString(header)
	selected := make([]RecalledItem, 0, min(maxItems, len(candidates)))

	for _, c := range candidates {
		if len(selected) >= maxItems {
			break
		}
		label := "topic/" + c.item.Slug
		if c.item.IsEpoch {
			label = c.item.Title
		}
		prefix := fmt.Sprintf("\n- [%s] (%s): ", label, c.item.Title)
		if c.item.IsEpoch {
			prefix = fmt.Sprintf("\n- [%s]: ", c.item.Title)
		}
		prefixRunes := utf8.RuneCountInString(prefix)
		remaining := maxRunes - usedRunes - prefixRunes
		if remaining < 60 {
			break
		}
		snippet := c.item.Snippet
		if utf8.RuneCountInString(snippet) > remaining {
			snippet = truncateRunes(snippet, remaining-1) + "…"
		}
		c.item.Snippet = snippet
		b.WriteString(prefix)
		b.WriteString(snippet)
		usedRunes += prefixRunes + utf8.RuneCountInString(snippet)
		selected = append(selected, c.item)
	}
	if len(selected) == 0 {
		return AutoRecallResult{}, nil
	}
	return AutoRecallResult{
		Items:       selected,
		ContextText: b.String(),
	}, nil
}

var asciiStopWords = map[string]bool{
	"in": true, "on": true, "at": true, "to": true, "of": true, "is": true, "it": true,
	"as": true, "by": true, "or": true, "be": true, "do": true, "so": true, "up": true,
	"no": true, "if": true, "we": true, "he": true, "me": true, "my": true, "an": true,
	"the": true, "and": true, "for": true, "with": true, "this": true, "that": true,
	"from": true, "have": true, "what": true, "when": true, "where": true, "which": true,
	"please": true, "help": true, "about": true, "into": true, "your": true, "their": true,
	"there": true, "they": true, "them": true, "then": true, "than": true, "will": true,
	"would": true, "could": true, "should": true, "just": true, "like": true, "make": true,
	"can": true, "how": true, "why": true, "are": true, "was": true, "were": true,
	"been": true, "being": true, "not": true, "but": true, "all": true, "any": true,
}

var cjkStopWords = map[string]bool{
	"什么": true, "怎么": true, "可以": true, "这个": true, "那个": true, "一下": true,
	"帮我": true, "请问": true, "我们": true, "你们": true, "他们": true, "还是": true,
	"或者": true, "因为": true, "所以": true, "如果": true, "但是": true, "就是": true,
	"没有": true, "已经": true, "需要": true, "现在": true, "这里": true, "那里": true,
	"为什么": true, "怎么样": true, "能不能": true,
}

func isCJKRune(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r)
}

func extractRecallTerms(query string) []string {
	var terms []string
	seen := make(map[string]bool)
	add := func(term string) {
		if len(terms) >= 24 || term == "" || seen[term] {
			return
		}
		seen[term] = true
		terms = append(terms, term)
	}

	var asciiBuf strings.Builder
	var cjkBuf []rune
	flushASCII := func() {
		if asciiBuf.Len() == 0 {
			return
		}
		word := strings.ToLower(asciiBuf.String())
		asciiBuf.Reset()
		if len(word) >= 2 && !asciiStopWords[word] {
			add(word)
		}
	}
	flushCJK := func() {
		if len(cjkBuf) == 0 {
			return
		}
		if len(cjkBuf) >= 2 && len(cjkBuf) <= 8 {
			full := string(cjkBuf)
			if !cjkStopWords[full] {
				add(full)
			}
		}
		for i := 0; i+1 < len(cjkBuf); i++ {
			bigram := string(cjkBuf[i : i+2])
			if !cjkStopWords[bigram] {
				add(bigram)
			}
		}
		cjkBuf = cjkBuf[:0]
	}

	for _, r := range query {
		switch {
		case isCJKRune(r):
			flushASCII()
			cjkBuf = append(cjkBuf, r)
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			flushCJK()
			asciiBuf.WriteRune(r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return terms
}

func scoreRecallMatch(terms []string, slug, title, body string) float64 {
	if len(terms) == 0 {
		return 0
	}
	lowerHeader := strings.ToLower(slug + " " + title)
	lowerBody := strings.ToLower(body)
	var weighted float64
	matched := 0
	for _, term := range terms {
		inHeader := strings.Contains(lowerHeader, term)
		inBody := strings.Contains(lowerBody, term)
		if !inHeader && !inBody {
			continue
		}
		matched++
		if inHeader {
			weighted += 2.0
		} else {
			weighted += 1.0
		}
	}
	if matched == 0 {
		return 0
	}
	score := weighted / float64(len(terms))
	if score > 1.5 {
		score = 1.5
	}
	return score
}

func recencyBonus(now, modTime time.Time) float64 {
	age := now.Sub(modTime)
	switch {
	case age <= 24*time.Hour:
		return 0.25
	case age <= 7*24*time.Hour:
		return 0.15
	case age <= 30*24*time.Hour:
		return 0.05
	default:
		return 0
	}
}

func extractBestSnippet(body string, terms []string, maxRunes int) string {
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	rawParas := strings.Split(normalized, "\n\n")
	type scoredPara struct {
		text  string
		hits  int
		index int
	}
	var paras []scoredPara
	for i, p := range rawParas {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		hits := 0
		for _, t := range terms {
			if strings.Contains(lower, t) {
				hits++
			}
		}
		paras = append(paras, scoredPara{text: trimmed, hits: hits, index: i})
	}
	if len(paras) == 0 {
		return ""
	}
	sort.SliceStable(paras, func(i, j int) bool {
		if paras[i].hits != paras[j].hits {
			return paras[i].hits > paras[j].hits
		}
		return paras[i].index < paras[j].index
	})
	var parts []string
	used := 0
	for _, p := range paras {
		compact := strings.Join(strings.Fields(p.text), " ")
		if compact == "" {
			continue
		}
		r := utf8.RuneCountInString(compact)
		if used == 0 {
			if r > maxRunes {
				return truncateRunes(compact, maxRunes-1) + "…"
			}
			parts = append(parts, compact)
			used += r
			continue
		}
		if p.hits == 0 || used+3+r > maxRunes {
			break
		}
		parts = append(parts, compact)
		used += 3 + r
	}
	return strings.Join(parts, " | ")
}

func isSnippetAlreadyVisible(snippet string, normalizedExcludes []string) bool {
	norm := normalizeMemoryText(snippet)
	if norm == "" {
		return true
	}
	for _, ex := range normalizedExcludes {
		if strings.Contains(ex, norm) {
			return true
		}
	}
	return false
}

func truncateRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == limit {
			return s[:i]
		}
		count++
	}
	return s
}

// formatEpochDisplayTitle builds a concise, human-readable label for an archived
// epoch file (e.g. "历史归档 · 第18轮" or "历史归档 · 11-25") so raw hex hashes
// never leak into user-facing UI chips or prompt labels.
func formatEpochDisplayTitle(body string, modTime time.Time) string {
	for line := range strings.SplitSeq(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if heading, ok := strings.CutPrefix(trimmed, "# "); ok {
			if idx := strings.Index(heading, "Epoch "); idx >= 0 {
				numPart := strings.TrimSpace(heading[idx+len("Epoch "):])
				if sp := strings.IndexAny(numPart, " \t[("); sp > 0 {
					numPart = numPart[:sp]
				}
				if numPart != "" {
					return "历史归档 · 第" + numPart + "段"
				}
			}
		}
	}
	if !modTime.IsZero() {
		return "历史归档 · " + modTime.Local().Format("01-02")
	}
	return "历史归档"
}
