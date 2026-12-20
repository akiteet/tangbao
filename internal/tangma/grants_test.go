package tangma

import (
	"testing"

	"tangbao/internal/indexdb"
	"tangbao/internal/tools"
)

func TestRequestKeyDistinguishesDeleteRecursiveAndNormalizesPaths(t *testing.T) {
	nonRec := tools.ToolApprovalPayload{Tool: "delete", Path: "./sub/dir", Recursive: false}
	rec := tools.ToolApprovalPayload{Tool: "delete", Path: "sub/dir", Recursive: true}
	cleanNonRec := tools.ToolApprovalPayload{Tool: "delete", Path: "sub/dir", Recursive: false}

	if requestKey(nonRec) != requestKey(cleanNonRec) {
		t.Fatalf("equivalent paths should produce identical requestKey: %s vs %s", requestKey(nonRec), requestKey(cleanNonRec))
	}
	if requestKey(nonRec) == requestKey(rec) {
		t.Fatal("delete with recursive=false and recursive=true must produce distinct requestKey values")
	}

	grant := indexdb.Grant{
		Mode: indexdb.Ask,
		Rules: []indexdb.GrantRule{
			{Tool: "delete", RequestKey: requestKey(nonRec), Decision: indexdb.RuleAllow},
		},
	}
	if dec, err := grantDecision(grant, cleanNonRec, "/proj"); err != nil || dec != "allow" {
		t.Fatalf("expected non-recursive delete grant to allow non-recursive delete, got dec=%q err=%v", dec, err)
	}
	if dec, err := grantDecision(grant, rec, "/proj"); err != nil || dec != "" {
		t.Fatalf("non-recursive delete grant MUST NOT allow recursive delete, got dec=%q err=%v", dec, err)
	}
}

func TestCommandPrefixStrictLexicalBoundaryAndShellMetaRejection(t *testing.T) {
	grant := indexdb.Grant{
		Mode: indexdb.Ask,
		Rules: []indexdb.GrantRule{
			{Tool: "bash", CommandPrefix: "git status", Decision: indexdb.RuleAllow},
		},
	}

	for _, allowed := range []string{
		"git status",
		"git status -s",
		"git status --porcelain",
		"  git status -u  ",
	} {
		dec, err := grantDecision(grant, tools.ToolApprovalPayload{Tool: "bash", Command: allowed}, "/proj")
		if err != nil || dec != "allow" {
			t.Errorf("expected %q to match prefix grant, got dec=%q err=%v", allowed, dec, err)
		}
	}

	for _, rejected := range []string{
		"git statusfoo",
		"git status_evil",
		"git status && rm -rf /",
		"git status || whoami",
		"git status; rm -rf /",
		"git status | cat /etc/passwd",
		"git status & calc",
		"git status $(whoami)",
		"git status `id`",
		"git status > /tmp/out",
		"git status < /etc/passwd",
		"git status\nrm -rf /",
		"git status\r\nwhoami",
		"git status\x00evil",
	} {
		dec, err := grantDecision(grant, tools.ToolApprovalPayload{Tool: "bash", Command: rejected}, "/proj")
		if err != nil || dec != "" {
			t.Errorf("expected %q to be REJECTED by prefix grant, got dec=%q err=%v", rejected, dec, err)
		}
	}
}
