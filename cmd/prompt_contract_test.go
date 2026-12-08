package cmd_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/polimo-dev/prompton-cli/internal/config"
)

const contractPath = "/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/contract"
const contractReply = `{"prompt_key":"support_reply","draft":{"content":{"kind":"decision","decision":{"state":{"id":9007199254740993},"questions":{"mood":{"type":"choice","criteria":{"-3":null,"+3":null}}}}},"response_contract":{"kind":"decision"}},"contracts":[{"version":1,"retired_at":null,"live_in_production":true,"breaking_changes":["prompt type changed"]}],"next_contract":2,"deployed":[{"environment":"production","contract":1,"revision":"v2026.09.30-2","api":"chat_completions","request_path":"/api/v1/chat/completions","content":{"kind":"chat"}}],"response_formats":{"decisions":{"choice":{"choice":"string"}}}}`

func TestPromptContractInspectsWithoutMutation(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle(contractPath, 200, contractReply)
	got := h.run("prompt", "contract", "support_reply", "--json")
	if got.code != 0 {
		t.Fatalf("code = %d: %s", got.code, got.stderr)
	}
	if got.json(t)["prompt_key"] != "support_reply" || !strings.Contains(got.stdout, "9007199254740993") {
		t.Fatalf("contract fields or numeric precision lost: %s", got.stdout)
	}
	body := got.json(t)
	if body["next_contract"] != float64(2) || body["contracts"].([]any)[0].(map[string]any)["breaking_changes"] == nil ||
		body["draft"].(map[string]any)["response_contract"] == nil {
		t.Fatalf("contract version fields lost: %s", got.stdout)
	}
	if paths := h.paths(); len(paths) != 1 || paths[0] != "GET "+contractPath {
		t.Fatalf("requests = %v", paths)
	}
	if h.requests[0].Body != "" {
		t.Fatalf("GET body = %s", h.requests[0].Body)
	}
}

func TestPromptContractInspectsCandidateFromFileOrStdin(t *testing.T) {
	for _, stdin := range []bool{false, true} {
		t.Run(map[bool]string{true: "stdin", false: "file"}[stdin], func(t *testing.T) {
			h := newHarness(t)
			h.login(config.File{Org: "personal", Project: "helpdesk"})
			h.handle(contractPath, 200, contractReply)
			candidate := `{"kind":"decision","engine":"liquid","decision":{"state":{"id":9007199254740993},"questions":{"mood":{"type":"choice","instructions":"Pick","criteria":{"-3":null,"+3":null}}}}}`
			file := "-"
			if stdin {
				h.stdin = strings.NewReader(candidate)
			} else {
				file = filepath.Join(t.TempDir(), "candidate.json")
				if err := os.WriteFile(file, []byte(candidate), 0600); err != nil {
					t.Fatal(err)
				}
			}
			got := h.run("prompt", "contract", "support_reply", "--candidate-file", file, "--json")
			if got.code != 0 {
				t.Fatalf("code = %d: %s", got.code, got.stderr)
			}
			if paths := h.paths(); len(paths) != 1 || paths[0] != "POST "+contractPath {
				t.Fatalf("requests = %v", paths)
			}
			if !strings.Contains(h.requests[0].Body, "9007199254740993") {
				t.Fatalf("candidate changed numeric precision: %s", h.requests[0].Body)
			}
			if h.lastBody()["candidate"].(map[string]any)["kind"] != "decision" {
				t.Fatalf("missing candidate wrapper: %s", h.requests[0].Body)
			}
		})
	}
}

func TestPromptContractRejectsMalformedCandidateWithoutRequest(t *testing.T) {
	for _, content := range []string{"", "null", "[]", "{", "{}", `{"kind":"audio"}`, `{"kind":"decision"}`, `{"kind":"decision","decision":[]}`, `{"kind":"chat","messages":null}`, `{"kind":"chat","messages":[]}`} {
		t.Run(content, func(t *testing.T) {
			h := newHarness(t)
			h.login(config.File{Org: "personal", Project: "helpdesk"})
			h.stdin = strings.NewReader(content)
			got := h.run("prompt", "contract", "support_reply", "--candidate-file", "-", "--json")
			if got.code != 2 || len(h.requests) != 0 || got.stdout != "" {
				t.Fatalf("result = %+v, requests = %v", got, h.paths())
			}
			if !json.Valid([]byte(got.stderr)) {
				t.Fatalf("error is not JSON: %s", got.stderr)
			}
		})
	}
}

func TestPromptContractMissingFileAndDeniedAccess(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	got := h.run("prompt", "contract", "support_reply", "--candidate-file", filepath.Join(t.TempDir(), "missing.json"))
	if got.code == 0 || len(h.requests) != 0 {
		t.Fatalf("missing file result = %+v, requests = %v", got, h.paths())
	}
	h.handle(contractPath, 404, `{"error":{"code":"not_found","message":"unknown project","details":{}}}`)
	got = h.run("prompt", "contract", "support_reply", "--json")
	if got.code != 1 || got.stdout != "" || !strings.Contains(got.stderr, "not_found") {
		t.Fatalf("denied result = %+v", got)
	}
}

const contractsBase = "/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/contracts/1/"

func TestPromptContractRetireAndReactivate(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle(contractsBase+"retire", 200, `{"version":1,"retired_at":"2026-12-08T09:00:00Z"}`)
	h.handle(contractsBase+"reactivate", 200, `{"version":1,"retired_at":null}`)

	got := h.run("prompt", "contract", "retire", "support_reply", "--contract", "1")
	if got.code != 0 || !strings.Contains(got.stdout, "v1") || !strings.Contains(got.stdout, "retired 2026-12-08 09:00Z") {
		t.Fatalf("retire = %+v", got)
	}
	got = h.run("prompt", "contract", "reactivate", "support_reply", "--contract", "1", "--json")
	if got.code != 0 {
		t.Fatalf("reactivate = %+v", got)
	}
	body := got.json(t)
	if retiredAt, ok := body["retired_at"]; !ok || retiredAt != nil || body["version"] != float64(1) {
		t.Fatalf("reactivate JSON = %s", got.stdout)
	}
	want := []string{"POST " + contractsBase + "retire", "POST " + contractsBase + "reactivate"}
	if paths := h.paths(); !reflect.DeepEqual(paths, want) {
		t.Fatalf("requests = %v", paths)
	}
}

func TestPromptContractStateRejectsBadContractWithoutRequest(t *testing.T) {
	for _, action := range []string{"retire", "reactivate"} {
		for _, flags := range [][]string{nil, {"--contract", "0"}, {"--contract", "-1"}, {"--contract", "two"}} {
			h := newHarness(t)
			h.login(config.File{Org: "personal", Project: "helpdesk"})
			got := h.run(append([]string{"prompt", "contract", action, "support_reply"}, flags...)...)
			if got.code != 2 || len(h.requests) != 0 {
				t.Fatalf("%s %v = %+v, requests = %v", action, flags, got, h.paths())
			}
		}
	}
}

func TestPromptContractRetireUnknownContractListsTheKnownOnes(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/contracts/9/retire", 404,
		`{"error":{"code":"not_found","message":"unknown contract: v9","details":{"contract":9,"contracts":[1,2]}}}`)
	got := h.run("prompt", "contract", "retire", "support_reply", "--contract", "9")
	if got.code != 1 || !strings.Contains(got.stderr, "contracts: 1, 2") {
		t.Fatalf("result = %+v", got)
	}
}

func TestPromptContractInspectsAPromptNamedLikeASubcommand(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	path := "/api/v1/orgs/personal/projects/helpdesk/prompts/retire/contract"
	h.handle(path, 200, `{"prompt_key":"retire"}`)
	got := h.run("prompt", "contract", "--json", "--", "retire")
	if got.code != 0 {
		t.Fatalf("result = %+v", got)
	}
	if paths := h.paths(); len(paths) != 1 || paths[0] != "GET "+path {
		t.Fatalf("requests = %v", paths)
	}
}
