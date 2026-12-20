package memory

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tangbao/agent"
	"tangbao/internal/indexdb"
)

func openEngine(t *testing.T, index *indexdb.DB, options Options) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	e, err := Open(dir, index, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := e.Close(); err != nil {
			t.Error(err)
		}
	})
	return e, dir
}

func startSession(t *testing.T, e *Engine, companion, logName string) *Session {
	t.Helper()
	s, err := e.StartSession(companion, SessionKindCompanion, logName)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func remember(t *testing.T, s *Session, request RememberRequest) RememberResult {
	t.Helper()
	result, err := s.Remember(request)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRememberQuotaAndJournal(t *testing.T) {
	e, dir := openEngine(t, nil, Options{UserQuotaBytes: 40, CompanionQuotaBytes: 40})
	s := startSession(t, e, "red", "")
	a := remember(t, s, RememberRequest{Text: "short note", Target: TargetUser})
	b := remember(t, s, RememberRequest{Text: strings.Repeat("b", 24)})
	if a.ID != "[U1]" || a.Warning != "" || b.ID != "[B1]" || !strings.Contains(b.Warning, "topics/<slug>.md") {
		t.Fatalf("unexpected quota results: %+v, %+v", a, b)
	}
	memoryPath := filepath.Join(dir, "companions", "red", "MEMORY.md")
	before := read(t, memoryPath)
	if len(before) != 32 {
		t.Fatalf("expected an exact 80%% boundary, got %d bytes", len(before))
	}
	full, err := s.Remember(RememberRequest{Text: "overflow"})
	if err == nil || full.Warning == "" || read(t, memoryPath) != before {
		t.Fatalf("expected quota rejection without mutation, got %+v, %v", full, err)
	}
	topic := remember(t, s, RememberRequest{Topic: "details", Text: strings.Repeat("details ", 20)})
	if topic.ID != "" || topic.Path != "companions/red/topics/details.md" {
		t.Fatalf("unexpected topic result: %+v", topic)
	}
	for _, request := range []ForgetRequest{{ID: b.ID}, {Topic: "details"}, {ID: a.ID}} {
		if err := s.Forget(request); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Forget(ForgetRequest{ID: b.ID}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected missing short ID, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(topic.Path))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("topic remains on disk: %v", err)
	}
	if got := read(t, memoryPath); got != "" {
		t.Fatalf("Companion memory after forget: %q", got)
	}
	other := startSession(t, e, "blue", "")
	if got := remember(t, other, RememberRequest{Text: "new user", Target: TargetUser}); got.ID != "[U2]" {
		t.Fatalf("reused global ID: %+v", got)
	}
	log := read(t, filepath.Join(dir, "companions", "red", "journal.jsonl"))
	decoder := json.NewDecoder(strings.NewReader(log))
	for i, want := range []journalEntry{
		{Action: "remember", Path: userFile, ID: "[U1]"},
		{Action: "remember", Path: "companions/red/MEMORY.md", ID: "[B1]"},
		{Action: "remember", Path: "companions/red/topics/details.md"},
		{Action: "forget", Path: "companions/red/MEMORY.md", ID: "[B1]"},
		{Action: "forget", Path: "companions/red/topics/details.md"},
		{Action: "forget", Path: userFile, ID: "[U1]"},
	} {
		var got journalEntry
		if err := decoder.Decode(&got); err != nil {
			t.Fatal(err)
		}
		if got.At.IsZero() || got.Action != want.Action || got.Path != want.Path || got.ID != want.ID {
			t.Fatalf("journal record %d: %+v", i, got)
		}
	}
	if err := decoder.Decode(new(journalEntry)); !errors.Is(err, io.EOF) {
		t.Fatalf("extra audit events: %v", err)
	}
}

func TestForgetMultilineAndStableID(t *testing.T) {
	e, dir := openEngine(t, nil, Options{})
	s := startSession(t, e, "red", "")
	memoryPath := filepath.Join(dir, "companions", "red", "MEMORY.md")
	write(t, memoryPath, "# Existing notes\n- [B9] Existing entry\n")
	a := remember(t, s, RememberRequest{Text: "first line\n\n- [B99] nested text"})
	b := remember(t, s, RememberRequest{Text: "independent entry"})
	if a.ID != "[B10]" || b.ID != "[B11]" {
		t.Fatalf("unexpected IDs: %s, %s", a.ID, b.ID)
	}
	for _, id := range []string{a.ID, b.ID} {
		if err := s.Forget(ForgetRequest{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(t, memoryPath); got != "# Existing notes\n- [B9] Existing entry\n" {
		t.Fatalf("remaining Markdown: %q", got)
	}
	reopened, err := Open(dir, nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := remember(t, startSession(t, reopened, "red", ""), RememberRequest{Text: "new entry"}); got.ID != "[B12]" {
		t.Fatalf("reused ID after reopening: %+v", got)
	}
}

func TestInvalidPaths(t *testing.T) {
	e, _ := openEngine(t, nil, Options{})
	s := startSession(t, e, "red", "")
	for _, slug := range []string{"..", "../blue", `..\blue`, "/escaped", "x.md", "X", "x:y", "x/../../y", strings.Repeat("x", 65)} {
		if _, err := s.Remember(RememberRequest{Topic: slug, Text: "text"}); err == nil {
			t.Errorf("remember accepted topic %q", slug)
		}
		if err := s.Forget(ForgetRequest{Topic: slug}); err == nil {
			t.Errorf("forget accepted topic %q", slug)
		}
		if _, err := e.StartSession(slug, SessionKindCompanion, ""); err == nil {
			t.Errorf("session accepted Companion %q", slug)
		}
	}
	if _, err := e.StartSession("red", SessionKindCompanion, "../journal.jsonl"); err == nil {
		t.Error("session accepted a path outside sessions")
	}
	if err := e.ExportZIP(io.Discard, "../red"); err == nil {
		t.Error("export accepted an invalid Companion")
	}
}

func TestSymlinkPaths(t *testing.T) {
	e, dir := openEngine(t, nil, Options{})
	s := startSession(t, e, "red", "current.jsonl")
	outside := filepath.Join(t.TempDir(), "outside.md")
	write(t, outside, "private")
	link := filepath.Join(dir, "companions", "red", "topics", "escape.md")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("cannot create file symlink: %v", err)
	}
	if _, err := s.Remember(RememberRequest{Topic: "escape", Text: "bad"}); err == nil {
		t.Error("remember followed topic symlink")
	}
	if err := s.Forget(ForgetRequest{Topic: "escape"}); err == nil {
		t.Error("forget allowed topic symlink")
	}
	if got := read(t, outside); got != "private" {
		t.Fatalf("external file changed: %q", got)
	}
	outsideLog := filepath.Join(filepath.Dir(outside), "outside.jsonl")
	write(t, outsideLog, `{"role":"user","content":"private"}`+"\n")
	if err := os.Symlink(outsideLog, s.LogPath()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Recall(t.Context(), RecallRequest{MsgRange: []int{1, 1}}); err == nil {
		t.Error("replay followed a session log symlink")
	}
	var data bytes.Buffer
	if err := e.ExportZIP(&data, "red"); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(data.Bytes()), int64(data.Len()))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range archive.File {
		if strings.HasSuffix(file.Name, "escape.md") || strings.HasSuffix(file.Name, "current.jsonl") {
			t.Errorf("archive followed a symlink: %s", file.Name)
		}
	}
}

func TestAuditUnavailablePreventsChanges(t *testing.T) {
	e, dir := openEngine(t, nil, Options{})
	s := startSession(t, e, "red", "")
	remember(t, s, RememberRequest{Topic: "details", Text: "retained"})
	journal := filepath.Join(dir, "companions", "red", "journal.jsonl")
	if err := os.Remove(journal); err != nil {
		t.Fatal(err)
	}
	if err := s.Forget(ForgetRequest{Topic: "details"}); err == nil {
		t.Fatal("deleted a topic without its audit journal")
	}
	if got := read(t, filepath.Join(dir, "companions", "red", "topics", "details.md")); got != "retained\n" {
		t.Fatalf("topic changed without audit trail: %q", got)
	}
}

func TestScopedRecall(t *testing.T) {
	index, err := indexdb.Open(t.Context(), filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer index.Close()
	e, dir := openEngine(t, index, Options{})
	red := startSession(t, e, "red", "conversation.jsonl")
	blue := startSession(t, e, "blue", "conversation.jsonl")
	for _, s := range []*Session{red, blue} {
		remember(t, s, RememberRequest{Topic: "glossary", Text: "Unique 英语词组"})
		write(t, s.LogPath(), `{"role":"user","content":"Unique 英语词组","msg_id":"`+s.companion+`"}`+"\n")
	}
	remember(t, blue, RememberRequest{Text: "Unique", Target: TargetUser})
	for _, keyword := range []string{"u", "UN", "Unique", "英", "英语", "英语词组"} {
		t.Run(keyword, func(t *testing.T) {
			current, err := red.Recall(t.Context(), RecallRequest{Keyword: keyword})
			if err != nil {
				t.Fatal(err)
			}
			wantTopics := 1
			if strings.Contains(strings.ToLower("Unique"), strings.ToLower(keyword)) {
				wantTopics++
			}
			if len(current.Topics) != wantTopics || len(current.Messages) != 1 || current.Messages[0].MsgID != "red" {
				t.Fatalf("current Companion results: %+v", current)
			}
			all, err := red.Recall(t.Context(), RecallRequest{Keyword: keyword, Scope: ScopeAll})
			if err != nil || len(all.Topics) != wantTopics+1 || len(all.Messages) != 2 {
				t.Fatalf("global results: %+v, %v", all, err)
			}
		})
	}
	if err := red.Forget(ForgetRequest{Topic: "glossary"}); err != nil {
		t.Fatal(err)
	}
	current, err := red.Recall(t.Context(), RecallRequest{Keyword: "英语"})
	if err != nil || len(current.Topics) != 0 {
		t.Fatalf("forgotten topic was recalled: %+v, %v", current, err)
	}
	write(t, filepath.Join(dir, "companions", "red", "topics", "manual.md"), "手工编辑")
	current, err = red.Recall(t.Context(), RecallRequest{Keyword: "手工"})
	if err != nil || len(current.Topics) != 1 {
		t.Fatalf("manual edit was not recalled: %+v, %v", current, err)
	}

	// Force the first index page to contain only another Companion's messages.
	var many strings.Builder
	for i := 0; i < indexdb.MaxPageSize+1; i++ {
		fmt.Fprintf(&many, "{\"role\":\"user\",\"content\":\"boundary\",\"msg_id\":\"blue-%d\"}\n", i)
	}
	write(t, blue.LogPath(), many.String())
	write(t, red.LogPath(), "{\"role\":\"user\",\"content\":\"boundary\",\"msg_id\":\"red-1\"}\n"+
		"{\"role\":\"assistant\",\"content\":\"boundary\",\"msg_id\":\"red-2\"}\n")
	if _, err := blue.Recall(t.Context(), RecallRequest{Keyword: "boundary"}); err != nil {
		t.Fatal(err)
	}
	page, err := red.Recall(t.Context(), RecallRequest{Keyword: "boundary", Limit: 1, Offset: 1})
	if err != nil || len(page.Messages) != 1 || page.Messages[0].MsgID != "red-2" {
		t.Fatalf("scoped pagination: %+v, %v", page, err)
	}
}

func TestMessageRangeLossless(t *testing.T) {
	e, _ := openEngine(t, nil, Options{})
	s := startSession(t, e, "red", "current.jsonl")
	other := startSession(t, e, "red", "other.jsonl")
	write(t, other.LogPath(), `{"role":"user","content":"other"}`+"\n")
	first := `{"role":"user","content":"old record"}` + "\n"
	second := `{ "role":"assistant", "content":"保留\n原文", "msg_id":"m2", "future_field":{"x":42} }` + "\r\n"
	third := `{"role":"tool","content":"` + strings.Repeat("large output ", 7000) + `"}`
	write(t, s.LogPath(), first+second+third)
	got, err := s.Recall(t.Context(), RecallRequest{MsgRange: []int{2, 3}})
	if err != nil || got.Replay != second+third {
		t.Fatalf("replay bytes changed: got %d bytes, want %d, error %v", len(got.Replay), len(second+third), err)
	}
	if read(t, s.LogPath()) != first+second+third {
		t.Fatal("replay changed its source")
	}
	for _, r := range [][]int{{}, {0, 1}, {2, 1}, {1, 2, 3}, {2, 4}} {
		if _, err := s.Recall(t.Context(), RecallRequest{MsgRange: r}); err == nil {
			t.Errorf("accepted invalid message range %v", r)
		}
	}
}

func TestFrozenSnapshot(t *testing.T) {
	e, dir := openEngine(t, nil, Options{})
	initial := startSession(t, e, "red", "")
	if _, err := os.Stat(filepath.Join(dir, "rooms")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "companions", "red", "persona.md"), "First persona\n")
	s := startSession(t, e, "red", "")
	remember(t, s, RememberRequest{Target: TargetUser, Text: "user note"})
	remember(t, s, RememberRequest{Text: "Companion note"})
	remember(t, s, RememberRequest{Topic: "details", Text: "Topic note"})
	write(t, filepath.Join(dir, "companions", "red", "persona.md"), "Edited persona\n")
	if got := initial.FrozenSnapshot(); got != (Snapshot{}) {
		t.Fatalf("first session changed: %+v", got)
	}
	if got := s.FrozenSnapshot(); got != (Snapshot{Persona: "First persona\n"}) {
		t.Fatalf("second session changed: %+v", got)
	}
	want := Snapshot{User: "- [U1] user note\n", Persona: "Edited persona\n", Memory: "- [B1] Companion note\n"}
	if got := startSession(t, e, "red", "").FrozenSnapshot(); got != want {
		t.Fatalf("new session snapshot: %+v", got)
	}
	if err := s.RefreshSnapshot(); err != nil {
		t.Fatal(err)
	}
	if got := s.FrozenSnapshot(); got != want {
		t.Fatalf("refreshed snapshot: %+v", got)
	}
}

func TestPlainTextZIP(t *testing.T) {
	e, dir := openEngine(t, nil, Options{})
	red := startSession(t, e, "red", "roomless.jsonl")
	blue := startSession(t, e, "blue", "")
	remember(t, red, RememberRequest{Topic: "details", Text: "red text"})
	remember(t, blue, RememberRequest{Topic: "details", Text: "blue text"})
	remember(t, red, RememberRequest{Target: TargetUser, Text: "global text"})
	write(t, red.LogPath(), `{"role":"user","content":"red message"}`+"\n")
	for _, path := range []string{"secrets.bin", "index.db", "companions/red/secrets.bin", "companions/red/topics/secrets.bin", "companions/red/sessions/attachment.png", "rooms/secrets.bin"} {
		write(t, filepath.Join(dir, filepath.FromSlash(path)), "secret-bytes")
	}
	for _, slug := range []string{"red", ""} {
		var data bytes.Buffer
		if err := e.ExportZIP(&data, slug); err != nil {
			t.Fatal(err)
		}
		archive, err := zip.NewReader(bytes.NewReader(data.Bytes()), int64(data.Len()))
		if err != nil {
			t.Fatal(err)
		}
		files := make(map[string]string)
		for _, f := range archive.File {
			r, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(r)
			if err := errors.Join(readErr, r.Close()); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(f.Name, "secrets") || bytes.Contains(body, []byte("secret-bytes")) {
				t.Fatalf("export exposed secrets through %s", f.Name)
			}
			files[f.Name] = string(body)
		}
		if len(files) == 0 || files["companions/red/topics/details.md"] != "red text\n" ||
			files["companions/red/journal.jsonl"] == "" || files["companions/red/sessions/roomless.jsonl"] != read(t, red.LogPath()) {
			t.Fatalf("incomplete archive for %q: %v", slug, files)
		}
		if slug == "" {
			if files["companions/blue/topics/details.md"] != "blue text\n" || files[userFile] != "- [U1] global text\n" {
				t.Fatalf("incomplete global archive: %v", files)
			}
		} else if len(files) != 5 {
			t.Fatalf("unexpected single-Companion archive: %v", files)
		}
	}
}

func TestArchiveEpochHiddenAndLegacyMigration(t *testing.T) {
	index, err := indexdb.Open(t.Context(), filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer index.Close()

	e, dir := openEngine(t, index, Options{})
	s := startSession(t, e, "red", "main.jsonl")
	remember(t, s, RememberRequest{Topic: "architecture", Text: "Clean user topic note"})

	// Archiving an epoch must store it under .epochs/, NEVER topics/.
	marker := agent.Message{
		Role:        "system",
		Name:        agent.ContextSummaryName,
		Epoch:       3,
		Content:     "Epoch #3 [msg #1..#8]\nArchived summary with unique-epoch-token.",
		PinnedFacts: []string{"pinned-epoch-fact"},
	}
	if err := s.ArchiveEpoch(t.Context(), marker); err != nil {
		t.Fatal(err)
	}
	topicEntries, err := os.ReadDir(filepath.Join(dir, "companions", "red", "topics"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range topicEntries {
		if strings.HasPrefix(entry.Name(), "epoch-") {
			t.Fatalf("ArchiveEpoch polluted topics/: %s", entry.Name())
		}
	}
	epochEntries, err := os.ReadDir(filepath.Join(dir, "companions", "red", ".epochs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(epochEntries) != 1 || !strings.HasPrefix(epochEntries[0].Name(), "epoch-") {
		t.Fatalf("expected archived epoch in .epochs/, got %+v", epochEntries)
	}

	// Legacy epoch-*.md files in topics/ must be migrated to .epochs/ on StartSession.
	legacyPath := filepath.Join(dir, "companions", "red", "topics", "epoch-legacy1234.md")
	write(t, legacyPath, "# main · Epoch 1\n\nLegacy-epoch-token content\n")
	// Even before StartSession migration runs, ListTopics must exclude epoch-*.md.
	listedBefore, err := e.ListTopics("red")
	if err != nil {
		t.Fatal(err)
	}
	if len(listedBefore) != 1 || listedBefore[0] != "architecture.md" {
		t.Fatalf("ListTopics leaked epoch file: %v", listedBefore)
	}

	reopened := startSession(t, e, "red", "main.jsonl")
	if _, err := os.Stat(legacyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy epoch file was not migrated out of topics/: %v", err)
	}
	if got := read(t, filepath.Join(dir, "companions", "red", ".epochs", "epoch-legacy1234.md")); !strings.Contains(got, "Legacy-epoch-token") {
		t.Fatalf("migrated epoch content mismatch: %q", got)
	}

	// Recall still finds both archived and migrated epochs stored in .epochs/.
	res, err := reopened.Recall(t.Context(), RecallRequest{Keyword: "unique-epoch-token"})
	if err != nil || len(res.Topics) != 1 {
		t.Fatalf("expected archived epoch in .epochs/ to remain recallable, got %+v, %v", res, err)
	}
	resLegacy, err := reopened.Recall(t.Context(), RecallRequest{Keyword: "Legacy-epoch-token"})
	if err != nil || len(resLegacy.Topics) != 1 {
		t.Fatalf("expected migrated epoch in .epochs/ to remain recallable, got %+v, %v", resLegacy, err)
	}
}

func TestRememberDeduplicationPruneAndManagement(t *testing.T) {
	e, dir := openEngine(t, nil, Options{})
	s := startSession(t, e, "red", "")

	first := remember(t, s, RememberRequest{Text: "Prefer concise Go code", Target: TargetUser, Source: "tool"})
	dup := remember(t, s, RememberRequest{Text: "  prefer   concise go CODE  ", Target: TargetUser, Source: "auto_flush"})
	if !dup.Deduplicated || dup.ID != first.ID {
		t.Fatalf("expected deduplicated USER.md write returning %s, got %+v", first.ID, dup)
	}

	b1 := remember(t, s, RememberRequest{Text: "Use vendor mode for go test"})
	bDup := remember(t, s, RememberRequest{Text: "use vendor mode for go test"})
	if !bDup.Deduplicated || bDup.ID != b1.ID {
		t.Fatalf("expected deduplicated MEMORY.md write returning %s, got %+v", b1.ID, bDup)
	}

	t1 := remember(t, s, RememberRequest{Topic: "workflow", Text: "Run scripts/check-contracts.ps1"})
	tDup := remember(t, s, RememberRequest{Topic: "workflow", Text: "run   scripts/check-contracts.ps1"})
	if !tDup.Deduplicated || tDup.Path != t1.Path {
		t.Fatalf("expected deduplicated topic write, got %+v", tDup)
	}

	// Manually inject a duplicate line and extra blank lines, then prune.
	memPath := filepath.Join(dir, "companions", "red", "MEMORY.md")
	write(t, memPath, "- [B1] Use vendor mode for go test\n\n\n- [B2] use vendor mode for go test\n- [B3] Keep PRs small\n")
	removed, err := e.PruneMemory("red", TargetCompanion)
	if err != nil || removed != 1 {
		t.Fatalf("PruneMemory = %d, %v; want 1, nil", removed, err)
	}
	if got := read(t, memPath); strings.Contains(got, "[B2]") || !strings.Contains(got, "[B3]") {
		t.Fatalf("unexpected pruned MEMORY.md: %q", got)
	}

	// Engine-level ForgetEntry and DeleteTopic audit cleanly.
	if err := e.ForgetEntry("red", "[B3]"); err != nil {
		t.Fatal(err)
	}
	if err := e.DeleteTopic("red", "workflow"); err != nil {
		t.Fatal(err)
	}
	changes, err := e.RecentChanges("red", 10)
	if err != nil || len(changes) < 3 {
		t.Fatalf("RecentChanges = %+v, %v", changes, err)
	}
	if changes[0].Action != "forget" || changes[0].Source != "user" || !strings.HasSuffix(changes[0].Path, "workflow.md") {
		t.Fatalf("newest change mismatch: %+v", changes[0])
	}
	if changes[1].Action != "forget" || changes[1].ID != "[B3]" {
		t.Fatalf("second newest change mismatch: %+v", changes[1])
	}
	if changes[2].Action != "prune" {
		t.Fatalf("third newest change mismatch: %+v", changes[2])
	}
}

func TestStatsAndAutoRecallScoringBudgetDedup(t *testing.T) {
	e, _ := openEngine(t, nil, Options{UserQuotaBytes: 4096, CompanionQuotaBytes: 4096})
	s := startSession(t, e, "red", "main.jsonl")

	remember(t, s, RememberRequest{Target: TargetUser, Text: "User prefers warm terracotta UI"})
	remember(t, s, RememberRequest{Text: "Core fact already in L1 memory"})
	remember(t, s, RememberRequest{Topic: "sqlite-wal", Text: "# SQLite WAL Notes\n\nEnable WAL mode and busy_timeout for concurrent SQLite readers."})
	remember(t, s, RememberRequest{Topic: "go-testing", Text: "# Go Testing\n\nAlways run go test with -mod=vendor on Windows."})
	remember(t, s, RememberRequest{Topic: "duplicate-only", Text: "Core fact already in L1 memory"})
	if err := s.ArchiveEpoch(t.Context(), agent.Message{
		Role: "system", Name: agent.ContextSummaryName, Epoch: 1,
		Content: "Epoch #1\nEarlier discussion about SQLite WAL locking.",
	}); err != nil {
		t.Fatal(err)
	}

	stats, err := e.Stats("red")
	if err != nil {
		t.Fatal(err)
	}
	if stats.UserEntries != 1 || stats.MemoryEntries != 1 || stats.TopicCount != 3 || stats.EpochArchiveCount != 1 {
		t.Fatalf("unexpected Stats: %+v", stats)
	}
	if stats.UserQuotaBytes != 4096 || stats.MemoryQuotaBytes != 4096 || stats.JournalEntries < 5 {
		t.Fatalf("unexpected quota/journal stats: %+v", stats)
	}

	// AutoRecall should rank sqlite-wal topic above hidden epoch archive and respect ExcludeTexts & MaxRunes.
	res, err := s.AutoRecall(t.Context(), "如何配置 SQLite WAL 模式？", AutoRecallOptions{
		MaxRunes:      400,
		MaxItems:      2,
		ExcludeTexts:  []string{"Core fact already in L1 memory"},
		IncludeEpochs: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) == 0 || res.Items[0].Slug != "sqlite-wal" {
		t.Fatalf("expected sqlite-wal ranked first, got %+v", res.Items)
	}
	for _, item := range res.Items {
		if strings.HasPrefix(item.Title, "epoch-") {
			t.Fatalf("AutoRecall leaked raw epoch filename in Title: %+v", item)
		}
		if item.IsEpoch && !strings.HasPrefix(item.Title, "历史归档") {
			t.Fatalf("expected human-readable archive title for epoch, got %q", item.Title)
		}
	}
	if strings.Contains(res.ContextText, "Core fact already in L1 memory") {
		t.Fatalf("AutoRecall re-injected excluded L1 text: %q", res.ContextText)
	}
	if len([]rune(res.ContextText)) > 420 {
		t.Fatalf("AutoRecall exceeded rune budget: %d runes", len([]rune(res.ContextText)))
	}

	// Query matching only excluded text should return empty result.
	empty, err := s.AutoRecall(t.Context(), "Core fact already in L1 memory", AutoRecallOptions{
		ExcludeTexts: []string{"Core fact already in L1 memory"},
	})
	if err != nil || len(empty.Items) != 0 || empty.ContextText != "" {
		t.Fatalf("expected excluded-only match to be skipped, got %+v, %v", empty, err)
	}
}

func TestRecallSQLCompanionIsolationAndSharedUser(t *testing.T) {
	index, err := indexdb.Open(t.Context(), filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer index.Close()

	e, dir := openEngine(t, index, Options{UserQuotaBytes: 4096, CompanionQuotaBytes: 4096})
	alpha := startSession(t, e, "alpha", "main.jsonl")
	beta := startSession(t, e, "beta", "main.jsonl")

	// Companion alpha has > MaxPageSize matching topics, an epoch archive, and messages.
	for i := 0; i < indexdb.MaxPageSize+20; i++ {
		remember(t, alpha, RememberRequest{
			Topic: fmt.Sprintf("note-%03d", i),
			Text:  fmt.Sprintf("alpha-only needle token %d", i),
		})
	}
	if err := alpha.ArchiveEpoch(t.Context(), agent.Message{
		Role: "system", Name: agent.ContextSummaryName, Epoch: 1,
		Content: "alpha-epoch needle token",
	}); err != nil {
		t.Fatal(err)
	}
	var alphaMsgs strings.Builder
	for i := 0; i < indexdb.MaxPageSize+20; i++ {
		fmt.Fprintf(&alphaMsgs, "{\"role\":\"user\",\"content\":\"needle token %d\",\"msg_id\":\"alpha-%d\"}\n", i, i)
	}
	write(t, alpha.LogPath(), alphaMsgs.String())

	// Shared USER.md and beta's own topics, epoch archive, and messages.
	remember(t, alpha, RememberRequest{Target: TargetUser, Text: "shared needle token in user"})
	remember(t, beta, RememberRequest{Topic: "beta-a", Text: "beta topic a needle token"})
	remember(t, beta, RememberRequest{Topic: "beta-b", Text: "beta topic b needle token"})
	if err := beta.ArchiveEpoch(t.Context(), agent.Message{
		Role: "system", Name: agent.ContextSummaryName, Epoch: 1,
		Content: "beta-epoch needle token",
	}); err != nil {
		t.Fatal(err)
	}
	write(t, beta.LogPath(), "{\"role\":\"user\",\"content\":\"needle token beta 1\",\"msg_id\":\"beta-1\"}\n"+
		"{\"role\":\"assistant\",\"content\":\"needle token beta 2\",\"msg_id\":\"beta-2\"}\n")

	// Trigger alpha indexing first so SQLite is populated with > MaxPageSize alpha hits.
	if _, err := alpha.Recall(t.Context(), RecallRequest{Keyword: "needle"}); err != nil {
		t.Fatal(err)
	}

	// beta.Recall must return USER.md + beta's topics + beta's .epochs, never alpha's.
	allBeta, err := beta.Recall(t.Context(), RecallRequest{Keyword: "needle", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(allBeta.Topics) != 4 || len(allBeta.Messages) != 2 {
		t.Fatalf("unexpected beta recall counts: topics=%d messages=%d (%+v)", len(allBeta.Topics), len(allBeta.Messages), allBeta)
	}
	for _, hit := range allBeta.Topics {
		if strings.Contains(hit.Path, "alpha") {
			t.Fatalf("beta topic recall leaked alpha hit: %+v", hit)
		}
	}
	for _, hit := range allBeta.Messages {
		if hit.CompanionID != "beta" {
			t.Fatalf("beta message recall leaked foreign hit: %+v", hit)
		}
	}

	// Verify SQL pagination on beta works accurately even with 120+ alpha hits.
	page1, err := beta.Recall(t.Context(), RecallRequest{Keyword: "needle", Limit: 2, Offset: 1})
	if err != nil || len(page1.Topics) != 2 || len(page1.Messages) != 1 || page1.Messages[0].MsgID != "beta-2" {
		t.Fatalf("beta paginated recall mismatch: %+v, %v", page1, err)
	}

	// External deletion of a topic file must be pruned from the index on next Recall.
	if err := os.Remove(filepath.Join(dir, "companions", "beta", "topics", "beta-b.md")); err != nil {
		t.Fatal(err)
	}
	afterDelete, err := beta.Recall(t.Context(), RecallRequest{Keyword: "needle", Limit: 20})
	if err != nil || len(afterDelete.Topics) != 3 {
		t.Fatalf("expected deleted topic pruned on recall, got %d topics (%+v), err=%v", len(afterDelete.Topics), afterDelete.Topics, err)
	}
}

func TestConcurrentRecallAndRemember(t *testing.T) {
	index, err := indexdb.Open(t.Context(), filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer index.Close()

	e, _ := openEngine(t, index, Options{UserQuotaBytes: 8192, CompanionQuotaBytes: 8192})
	red := startSession(t, e, "red", "main.jsonl")
	blue := startSession(t, e, "blue", "main.jsonl")
	remember(t, red, RememberRequest{Topic: "shared", Text: "concurrent recall alpha"})
	remember(t, blue, RememberRequest{Topic: "shared", Text: "concurrent recall beta"})
	write(t, red.LogPath(), `{"role":"user","content":"concurrent message red","msg_id":"r1"}`+"\n")
	write(t, blue.LogPath(), `{"role":"user","content":"concurrent message blue","msg_id":"b1"}`+"\n")

	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			s := red
			if id%2 == 1 {
				s = blue
			}
			for j := 0; j < 5; j++ {
				res, err := s.Recall(t.Context(), RecallRequest{Keyword: "concurrent"})
				if err != nil {
					errs <- err
					return
				}
				if len(res.Topics) == 0 || len(res.Messages) == 0 {
					errs <- fmt.Errorf("empty recall result for %s: %+v", s.Companion(), res)
					return
				}
				if _, err := s.AutoRecall(t.Context(), "concurrent recall", AutoRecallOptions{}); err != nil {
					errs <- err
					return
				}
				if _, err := e.Stats(s.Companion()); err != nil {
					errs <- err
					return
				}
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 4; i++ {
			if _, err := red.Remember(RememberRequest{Topic: fmt.Sprintf("extra-%d", i), Text: "concurrent extra"}); err != nil {
				errs <- err
				return
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func BenchmarkRecallScopedWithNoisyNeighbor(b *testing.B) {
	index, err := indexdb.Open(b.Context(), filepath.Join(b.TempDir(), "index.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer index.Close()

	e, err := Open(b.TempDir(), index, Options{UserQuotaBytes: 8192, CompanionQuotaBytes: 8192})
	if err != nil {
		b.Fatal(err)
	}
	defer e.Close()

	alpha, err := e.StartSession("alpha", SessionKindCompanion, "main.jsonl")
	if err != nil {
		b.Fatal(err)
	}
	beta, err := e.StartSession("beta", SessionKindCompanion, "main.jsonl")
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if _, err := alpha.Remember(RememberRequest{
			Topic: fmt.Sprintf("t-%03d", i),
			Text:  fmt.Sprintf("benchtarget noisy %d", i),
		}); err != nil {
			b.Fatal(err)
		}
	}
	if _, err := beta.Remember(RememberRequest{Topic: "target", Text: "benchtarget beta"}); err != nil {
		b.Fatal(err)
	}
	if _, err := beta.Recall(b.Context(), RecallRequest{Keyword: "benchtarget"}); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := beta.Recall(b.Context(), RecallRequest{Keyword: "benchtarget", Limit: 5})
		if err != nil || len(res.Topics) != 1 {
			b.Fatalf("unexpected recall result: %+v, %v", res, err)
		}
	}
}
