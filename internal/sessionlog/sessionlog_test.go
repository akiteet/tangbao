package sessionlog

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"tangbao/agent"
	"tangbao/agent/dialect"
)

func TestSessionLogMetadataRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	old := "{\"role\":\"user\",\"content\":\"legacy\"}\n"
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	want := Record{
		Message: agent.Message{
			Role: "assistant", Content: "回复", MsgID: "message-2", ReplyTo: "message-1",
			RunID: "run-1", Lane: "deep", CompanionID: "companion-1", Mentions: []string{"companion-2", "companion-3"},
		},
		Timestamp: json.RawMessage(`123`),
		Offset:    int64(len(old)),
	}
	if err := AppendRecord(path, want); err != nil {
		t.Fatal(err)
	}
	records, bad, err := Read(path)
	if err != nil || bad != 0 || len(records) != 2 {
		t.Fatalf("read metadata journal: %v, malformed=%d, records=%d", err, bad, len(records))
	}
	legacy := Record{Message: agent.Message{Role: "user", Content: "legacy"}, Line: []byte(old)}
	if !reflect.DeepEqual(records[0], legacy) {
		t.Fatalf("legacy record = %+v", records[0])
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(records[1].Line, &wire); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"msg_id", "reply_to", "run_id", "lane", "companion_id", "mentions"} {
		if _, ok := wire[key]; !ok {
			t.Errorf("missing JSON field %q", key)
		}
	}
	records[1].Line = nil
	if !reflect.DeepEqual(records[1], want) {
		t.Fatalf("record = %+v, want %+v", records[1], want)
	}
}

func TestSessionLogThinkingBlocksRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "thinking.jsonl")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	plain := agent.Message{Role: "user", Content: "hi"}
	withThinking := agent.Message{
		Role:      "assistant",
		Content:   "checking",
		Reasoning: "plan step",
		ThinkingBlocks: []dialect.ThinkingBlock{
			{Type: "thinking", Thinking: "plan step", Signature: "sig_xyz"},
			{Type: "redacted_thinking", Data: "opaque_123"},
		},
		ToolCalls: []agent.ToolCall{{ID: "toolu_1", Name: "web_search", Input: json.RawMessage(`{"q":"test"}`)}},
	}
	if err := Append(path, plain); err != nil {
		t.Fatal(err)
	}
	if err := Append(path, withThinking); err != nil {
		t.Fatal(err)
	}
	records, bad, err := Read(path)
	if err != nil || bad != 0 || len(records) != 2 {
		t.Fatalf("Read: err=%v bad=%d len=%d", err, bad, len(records))
	}
	if strings.Contains(string(records[0].Line), "thinkingBlocks") {
		t.Fatalf("plain message must omit thinkingBlocks: %s", records[0].Line)
	}
	if !reflect.DeepEqual(records[1].Message.ThinkingBlocks, withThinking.ThinkingBlocks) {
		t.Fatalf("round-trip ThinkingBlocks = %+v, want %+v", records[1].Message.ThinkingBlocks, withThinking.ThinkingBlocks)
	}
}

func TestObservationMaskingPreservesJournalBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.jsonl")
	legacy := "{\"role\":\"user\",\"content\":\"old task\",\"timestamp\":42}\r\n"
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("数据库\n", 165)
	const rounds = 16
	for i := range rounds {
		id := fmt.Sprintf("call-%d", i)
		result := agent.Message{Role: "tool", ToolCallID: id, Content: body}
		if i == 0 {
			result.MsgID = "observation-1"
		}
		if i == 1 {
			result.Content = strings.Repeat("x", 1536)
		}
		if i != 0 {
			if err := Append(path, agent.Message{Role: "user", Content: "next"}); err != nil {
				t.Fatal(err)
			}
		}
		for _, m := range []agent.Message{
			{Role: "assistant", ToolCalls: []agent.ToolCall{{ID: id, Name: "read"}}},
			result,
			{Role: "assistant", Content: "done"},
		} {
			if err := Append(path, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var messages []agent.Message
	bad, err := Visit(path, func(r Record) error {
		if r.Offset == 0 && (string(r.Line) != legacy || string(r.Timestamp) != "42") {
			t.Fatalf("legacy record changed: %+v", r)
		}
		messages = append(messages, r.Message)
		return nil
	})
	if err != nil || bad != 0 {
		t.Fatalf("visit: %d, %v", bad, err)
	}
	view := (&agent.Session{Messages: messages}).ContextSnapshot()
	for i := range rounds {
		j := i*4 + 2
		want := messages[j].Content
		if i < 12 && i != 1 {
			handle := messages[j].MsgID
			if handle == "" {
				handle = fmt.Sprintf("#%d", j+1)
			}
			want = fmt.Sprintf("[Tool output omitted, msg_id=%q]", handle)
		}
		if view[j].Content != want || view[j].ToolCallID != messages[j].ToolCallID {
			t.Fatalf("round %d has an incorrect model result", i)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("journal changed: %v", err)
	}
}

func TestEpochAndPinnedMarkersRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	cut := 2
	messages := []agent.Message{
		{Role: "user", Content: "older"},
		{Role: "assistant", Content: "done"},
		{Role: "system", Name: agent.ContextSummaryName, Epoch: 1, RangeStart: 1, RangeEnd: 2,
			Content: "Epoch #1 [msg #1..#2]\nSummary", SummaryAt: &cut, PinnedFacts: []string{"original\n fact"}},
		{Role: "system", Name: agent.PinnedFactsName, PinnedFacts: []string{"另一条"}},
		{Role: "user", Content: "live"},
	}
	for _, m := range messages {
		if err := Append(path, m); err != nil {
			t.Fatal(err)
		}
	}
	var restored []agent.Message
	bad, err := Visit(path, func(record Record) error {
		restored = append(restored, record.Message)
		return nil
	})
	if err != nil || bad != 0 || !reflect.DeepEqual(messages, restored) {
		t.Fatalf("round-trip: %+v, %d, %v", restored, bad, err)
	}
	session := &agent.Session{Messages: restored, ContextWindow: 1,
		Append: func(m agent.Message) error { return Append(path, m) }}
	view := session.ContextSnapshot()
	if len(view) != 3 || view[0].Epoch != 1 || !reflect.DeepEqual(view[1].PinnedFacts, []string{"original\n fact", "另一条"}) || view[2].Content != "live" {
		t.Fatalf("restored view: %+v", view)
	}
	for _, m := range []agent.Message{{Role: "assistant", Content: "done"}, {Role: "user", Content: "active"}} {
		if err := session.AppendPending(m); err != nil {
			t.Fatal(err)
		}
	}
	if count, err := session.Compact(context.Background(), nil); err != nil || count != 2 {
		t.Fatalf("second epoch: %d, %v", count, err)
	}
	records, bad, err := Read(path)
	if err != nil || bad != 0 || len(records) != 8 {
		t.Fatalf("replay: %d records, %d malformed, %v", len(records), bad, err)
	}
	marker := records[7]
	if marker.Epoch != 2 || marker.RangeStart != 5 || marker.RangeEnd != 6 ||
		records[marker.RangeStart-1].Content != "live" || records[marker.RangeEnd-1].Content != "done" {
		t.Fatalf("epoch ordinals do not match JSONL replay: %+v", marker)
	}
	restored = nil
	for _, record := range records {
		restored = append(restored, record.Message)
	}
	if !reflect.DeepEqual(session.ContextSnapshot(), (&agent.Session{Messages: restored}).ContextSnapshot()) {
		t.Fatal("model view changed after loading journal with multiple markers")
	}
}

func TestSessionLogReadAndRepair(t *testing.T) {
	valid := "{\"role\":\"user\",\"content\":\"first\",\"timestamp\":123}\n"
	middle := "{bad}\n"
	answer := "{\"role\":\"assistant\",\"content\":\"answer\"}\n"
	fragment := "{\"role\":\"tool\""
	original := valid + middle + answer + fragment
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	records, bad, err := Read(path)
	if err != nil || bad != 2 || len(records) != 2 || string(records[0].Timestamp) != "123" || records[1].Message.Content != "answer" {
		t.Fatalf("records=%#v bad=%d err=%v", records, bad, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != original {
		t.Fatalf("read modified file: %q, %v", data, err)
	}
	if err := Append(path, agent.Message{Role: "tool", Content: "result"}); err != nil {
		t.Fatal(err)
	}
	want := valid + middle + answer + "{\"role\":\"tool\",\"content\":\"result\"}\n"
	if data, err := os.ReadFile(path); err != nil || string(data) != want {
		t.Fatalf("repaired file=%q err=%v", data, err)
	}
}

func TestSessionLogTailAndMultipleFiles(t *testing.T) {
	for _, tail := range []string{"{\"role\":\"user\",\"content\":\"first\"}", "{\"role\":\"invalid\"}", "{bad}\n", "  "} {
		t.Run(tail, func(t *testing.T) {
			dir := t.TempDir()
			var results [][]Record
			for _, name := range []string{"one", "two"} {
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, []byte(tail), 0600); err != nil {
					t.Fatal(err)
				}
				if err := Append(path, agent.Message{Role: "assistant", Content: "next"}); err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				separator := "\n"
				if tail[len(tail)-1] == '\n' {
					separator = ""
				}
				want := tail + separator + "{\"role\":\"assistant\",\"content\":\"next\"}\n"
				if string(data) != want {
					t.Fatalf("got %q want %q", data, want)
				}
				records, _, err := Read(path)
				if err != nil {
					t.Fatal(err)
				}
				results = append(results, records)
			}
			if !reflect.DeepEqual(results[0], results[1]) {
				t.Fatalf("different records: %#v", results)
			}
		})
	}
}

func TestSessionLogRejectsInvalidRole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Append(path, agent.Message{Role: "invalid"}); err == nil {
		t.Fatal("accepted invalid role")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
		t.Fatalf("file changed: %q, %v", data, err)
	}
}

func TestAppendRoutesLedgerMarkers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal")
	if err := os.WriteFile(path, []byte(""), 0600); err != nil {
		t.Fatal(err)
	}
	marker := agent.Message{Role: "system", Name: agent.LedgerMarker, Content: `{"executionId":"exec-1","toolCallId":"call-1","toolName":"read","status":"succeeded"}`}
	if err := Append(path, marker); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || len(data) != 0 {
		t.Fatalf("conversation journal changed: %q, %v", data, err)
	}
	records, err := ReconcileLedger(path)
	if err != nil || len(records) != 1 || records[0].ExecutionID != "exec-1" || records[0].ToolCallID != "call-1" || records[0].Status != "succeeded" {
		t.Fatalf("ledger: %+v, %v", records, err)
	}
	before, err := os.ReadFile(path + ".tools.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	marker.Content = "{invalid"
	if err := Append(path, marker); err == nil {
		t.Fatal("accepted malformed ledger marker")
	}
	after, err := os.ReadFile(path + ".tools.jsonl")
	if err != nil || string(after) != string(before) {
		t.Fatalf("invalid marker changed ledger: %q, %v", after, err)
	}
}

func TestReconcileLedgerPreservesSkippedAndVerifiesUnverified(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "journal")
	target := filepath.Join(dir, "out.txt")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	// sha256("hello") = 2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824
	if err := AppendLedger(path, agent.ToolLedgerRecord{
		ExecutionID: "exec-skip", ToolCallID: "c-skip", ToolName: "send", Status: "skipped", ErrorCategory: "steered_before_start",
	}); err != nil {
		t.Fatal(err)
	}
	if err := AppendLedger(path, agent.ToolLedgerRecord{
		ExecutionID: "exec-unverified-write", ToolCallID: "c-write", ToolName: "write", Status: "unverified",
		FilePath: target, ExpectedHash: "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824",
	}); err != nil {
		t.Fatal(err)
	}
	if err := AppendLedger(path, agent.ToolLedgerRecord{
		ExecutionID: "exec-unverified-send", ToolCallID: "c-send", ToolName: "send", Status: "unverified", ErrorCategory: "interrupted",
	}); err != nil {
		t.Fatal(err)
	}

	records, err := ReconcileLedger(path)
	if err != nil {
		t.Fatalf("ReconcileLedger: %v", err)
	}
	got := map[string]string{}
	for _, r := range records {
		got[r.ExecutionID] = r.Status
	}
	if got["exec-skip"] != "skipped" || got["exec-unverified-write"] != "succeeded" || got["exec-unverified-send"] != "unverified" {
		t.Fatalf("unexpected reconciled statuses: %+v", got)
	}
}

func TestConcurrentAppendZeroLostRecordsAndCleanRegistry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "concurrent.jsonl")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}

	const workers = 16
	const perWorker = 25
	var wg sync.WaitGroup
	errs := make(chan error, workers*perWorker*2)

	for w := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range perWorker {
				msg := agent.Message{
					Role:    "user",
					MsgID:   fmt.Sprintf("w%d-m%d", worker, i),
					Content: fmt.Sprintf("worker %d message %d", worker, i),
				}
				if _, err := AppendIndexed(path, msg); err != nil {
					errs <- err
				}
				if err := AppendLedger(path, agent.ToolLedgerRecord{
					ExecutionID: fmt.Sprintf("exec-%d-%d", worker, i),
					ToolCallID:  fmt.Sprintf("call-%d-%d", worker, i),
					ToolName:    "read",
					Status:      "succeeded",
				}); err != nil {
					errs <- err
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent append failed: %v", err)
	}

	records, bad, err := Read(path)
	if err != nil || bad != 0 {
		t.Fatalf("Read failed: bad=%d, err=%v", bad, err)
	}
	wantTotal := workers * perWorker
	if len(records) != wantTotal {
		t.Fatalf("got %d records, want %d", len(records), wantTotal)
	}
	seenMsg := make(map[string]bool, wantTotal)
	seenOffset := make(map[int64]bool, wantTotal)
	for _, r := range records {
		if seenMsg[r.MsgID] {
			t.Fatalf("duplicate msg_id %q", r.MsgID)
		}
		seenMsg[r.MsgID] = true
		if seenOffset[r.Offset] {
			t.Fatalf("duplicate offset %d", r.Offset)
		}
		seenOffset[r.Offset] = true
	}

	ledgerRecords, err := ReconcileLedger(path)
	if err != nil {
		t.Fatalf("ReconcileLedger failed: %v", err)
	}
	if len(ledgerRecords) != wantTotal {
		t.Fatalf("got %d ledger records, want %d", len(ledgerRecords), wantTotal)
	}

	pathLocks.Lock()
	remaining := len(pathLocks.entries)
	pathLocks.Unlock()
	if remaining != 0 {
		t.Fatalf("pathLocks registry leaked %d entries", remaining)
	}
}

func TestVisitMultiChunkAndRejectsOversizedLine(t *testing.T) {
	dir := t.TempDir()
	// Multi-chunk valid line (> 64 KiB bufio buffer, <= MaxRecordLineBytes).
	largePath := filepath.Join(dir, "large.jsonl")
	largeContent := strings.Repeat("a", 256*1024)
	if err := os.WriteFile(largePath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Append(largePath, agent.Message{Role: "user", Content: largeContent}); err != nil {
		t.Fatal(err)
	}
	records, bad, err := Read(largePath)
	if err != nil || bad != 0 || len(records) != 1 || records[0].Content != largeContent {
		t.Fatalf("multi-chunk Read failed: len=%d bad=%d err=%v", len(records), bad, err)
	}

	// Oversized line exceeding MaxRecordLineBytes must be rejected without OOM.
	oversizedPath := filepath.Join(dir, "oversized.jsonl")
	oversizedLine := `{"role":"user","content":"` + strings.Repeat("x", MaxRecordLineBytes) + `"}` + "\n"
	if err := os.WriteFile(oversizedPath, []byte(oversizedLine), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Read(oversizedPath); err == nil || !strings.Contains(err.Error(), ErrRecordTooLarge.Error()) {
		t.Fatalf("expected ErrRecordTooLarge, got %v", err)
	}
}
