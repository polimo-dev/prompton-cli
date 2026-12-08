package cmd_test

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/polimo-dev/prompton-cli/internal/config"
	"github.com/polimo-dev/prompton-cli/internal/meta"
)

// ---- exit codes and credential handling -----------------------------------

func TestWhoamiWithoutALoginFails(t *testing.T) {
	h := newHarness(t)
	got := h.run("whoami", "--host", h.srv.URL)

	if got.code != 1 {
		t.Errorf("exit = %d, want 1", got.code)
	}
	if !strings.Contains(got.stderr, "not logged in") {
		t.Errorf("stderr = %q, want an instruction to log in", got.stderr)
	}
	if len(h.requests) != 0 {
		t.Errorf("no request should be attempted without a token, got %v", h.paths())
	}
}

func TestUnknownCommandIsAUsageError(t *testing.T) {
	h := newHarness(t)
	got := h.run("frobnicate")
	if got.code != 2 {
		t.Errorf("exit = %d, want 2 for a usage mistake", got.code)
	}
}

func TestUnknownFlagIsAUsageError(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	got := h.run("orgs", "list", "--nope")
	if got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
}

func TestWrongArgumentCountIsAUsageError(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	got := h.run("prompt", "get")
	if got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
	if !strings.Contains(got.stderr, "<key>") {
		t.Errorf("stderr = %q, want the expected argument named", got.stderr)
	}
}

func TestMissingOrgIsAUsageError(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{})
	got := h.run("projects", "list")
	if got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
	if !strings.Contains(got.stderr, "--org") {
		t.Errorf("stderr = %q, want a pointer to --org", got.stderr)
	}
}

func TestMissingProjectIsAUsageError(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	got := h.run("prompt", "list")
	if got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
	if !strings.Contains(got.stderr, "--project") {
		t.Errorf("stderr = %q, want a pointer to --project", got.stderr)
	}
}

func TestServerErrorExitsOne(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	h.handle("/api/v1/orgs", 401, `{"error":{"code":"unauthorized","message":"token revoked","details":{}}}`)

	got := h.run("orgs", "list")
	if got.code != 1 {
		t.Errorf("exit = %d, want 1", got.code)
	}
	if !strings.Contains(got.stderr, "token revoked") {
		t.Errorf("stderr = %q", got.stderr)
	}
}

func TestJSONErrorsGoToStderrAsAnEnvelope(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	h.handle("/api/v1/orgs", 404, `{"error":{"code":"not_found","message":"nope","details":{}}}`)

	got := h.run("orgs", "list", "--json")
	if got.code != 1 {
		t.Errorf("exit = %d, want 1", got.code)
	}
	if strings.TrimSpace(got.stdout) != "" {
		t.Errorf("stdout must stay empty on failure, got %q", got.stdout)
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Status  int    `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(got.stderr), &env); err != nil {
		t.Fatalf("stderr is not a JSON envelope: %v\n%s", err, got.stderr)
	}
	if env.Error.Code != "not_found" || env.Error.Status != 404 {
		t.Errorf("envelope = %+v", env.Error)
	}
}

// ---- precedence -----------------------------------------------------------

func TestFlagTokenBeatsEnvironmentAndFile(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Token: "file-token", Org: "personal"})
	t.Setenv("PTN_TOKEN", "env-token")
	h.handle("/api/v1/orgs", 200, `{"organizations":[]}`)

	got := h.run("orgs", "list", "--token", "flag-token")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if auth := h.requests[0].Auth; auth != "Bearer flag-token" {
		t.Errorf("Authorization = %q, want the flag to win", auth)
	}
}

func TestEnvironmentTokenBeatsFile(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Token: "file-token", Org: "personal"})
	t.Setenv("PTN_TOKEN", "env-token")
	h.handle("/api/v1/orgs", 200, `{"organizations":[]}`)

	if got := h.run("orgs", "list"); got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if auth := h.requests[0].Auth; auth != "Bearer env-token" {
		t.Errorf("Authorization = %q, want the environment to win over the file", auth)
	}
}

func TestFlagOrgBeatsTheConfiguredDefault(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	h.handle("/api/v1/orgs/acme/projects", 200, `{"projects":[]}`)

	if got := h.run("projects", "list", "--org", "acme"); got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if h.requests[0].Path != "/api/v1/orgs/acme/projects" {
		t.Errorf("path = %q, want the flag org", h.requests[0].Path)
	}
}

// ---- login ----------------------------------------------------------------

const deviceCodeReply = `{"device_code":"opaque","user_code":"ABCD-EFGH",
  "verification_uri":"https://prompton.example/device",
  "verification_uri_complete":"https://prompton.example/device?code=ABCD-EFGH",
  "expires_in":900,"interval":0}`

func TestLoginStoresTheSessionAndAdoptsTheOnlyOrg(t *testing.T) {
	h := newHarness(t)
	h.handle("/api/v1/device/code", 200, deviceCodeReply)
	h.handle("/api/v1/device/token", 200, `{"token":"cli-session","user":{"id":"u1","email":"ada@example.com"},
	  "organizations":[{"id":"o1","name":"Ada","slug":null,"personal":true}]}`)

	got := h.run("login", "--host", h.srv.URL, "--no-browser")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if !strings.Contains(got.stdout, "ABCD-EFGH") {
		t.Errorf("the user code must be shown:\n%s", got.stdout)
	}
	if !strings.Contains(got.stdout, "ada@example.com") {
		t.Errorf("the signed-in identity must be confirmed:\n%s", got.stdout)
	}

	saved := h.config()
	if saved.Token != "cli-session" {
		t.Errorf("token = %q", saved.Token)
	}
	if saved.Org != "personal" {
		t.Errorf("org = %q, want a single org adopted automatically", saved.Org)
	}
	if saved.User == nil || saved.User.Email != "ada@example.com" {
		t.Errorf("user = %+v", saved.User)
	}
	if len(saved.Orgs) != 1 {
		t.Errorf("organizations = %+v", saved.Orgs)
	}
	if saved.Host != h.srv.URL {
		t.Errorf("host = %q", saved.Host)
	}

	info, err := os.Stat(h.path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("config mode = %o, want 600", perm)
	}
}

func TestLoginWithSeveralOrgsLeavesTheChoiceOpen(t *testing.T) {
	h := newHarness(t)
	h.handle("/api/v1/device/code", 200, deviceCodeReply)
	h.handle("/api/v1/device/token", 200, `{"token":"cli-session","user":{"id":"u1","email":"ada@example.com"},
	  "organizations":[{"id":"o1","name":"Ada","slug":null,"personal":true},
	                   {"id":"o2","name":"Acme","slug":"acme","personal":false}]}`)

	got := h.run("login", "--host", h.srv.URL, "--no-browser")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if saved := h.config(); saved.Org != "" {
		t.Errorf("org = %q, want no guess when there are two", saved.Org)
	}
	if !strings.Contains(got.stderr, "use --org") {
		t.Errorf("stderr = %q, want advice on picking an org", got.stderr)
	}
}

func TestLoginWithOrgFlagPicksIt(t *testing.T) {
	h := newHarness(t)
	h.handle("/api/v1/device/code", 200, deviceCodeReply)
	h.handle("/api/v1/device/token", 200, `{"token":"cli-session","user":{"id":"u1","email":"ada@example.com"},
	  "organizations":[{"id":"o1","name":"Ada","slug":null,"personal":true},
	                   {"id":"o2","name":"Acme","slug":"acme","personal":false}]}`)

	got := h.run("login", "--host", h.srv.URL, "--no-browser", "--org", "acme")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if saved := h.config(); saved.Org != "acme" {
		t.Errorf("org = %q", saved.Org)
	}
}

func TestLoginWithAnOrgYouAreNotInIsAUsageError(t *testing.T) {
	h := newHarness(t)
	h.handle("/api/v1/device/code", 200, deviceCodeReply)
	h.handle("/api/v1/device/token", 200, `{"token":"cli-session","user":{"id":"u1"},
	  "organizations":[{"id":"o1","name":"Ada","slug":null,"personal":true}]}`)

	got := h.run("login", "--host", h.srv.URL, "--no-browser", "--org", "somebody-else")
	if got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
}

func TestLoginJSONDoesNotLeakTheTokenToStdout(t *testing.T) {
	h := newHarness(t)
	h.handle("/api/v1/device/code", 200, deviceCodeReply)
	h.handle("/api/v1/device/token", 200, `{"token":"cli-session","user":{"id":"u1","email":"ada@example.com"},
	  "organizations":[{"id":"o1","name":"Ada","slug":null,"personal":true}]}`)

	got := h.run("login", "--host", h.srv.URL, "--no-browser", "--json")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	payload := got.json(t)
	if payload["org"] != "personal" {
		t.Errorf("payload = %v", payload)
	}
	if strings.Contains(got.stdout, "cli-session") {
		t.Error("the session token must not be printed; it lives in the config file")
	}
	if !strings.Contains(got.stderr, "ABCD-EFGH") {
		t.Error("under --json the human prompts belong on stderr")
	}
}

func TestLoginDeniedExitsOne(t *testing.T) {
	h := newHarness(t)
	h.handle("/api/v1/device/code", 200, deviceCodeReply)
	h.handle("/api/v1/device/token", 400, `{"error":{"code":"access_denied","message":"denied","details":{}}}`)

	got := h.run("login", "--host", h.srv.URL, "--no-browser")
	if got.code != 1 {
		t.Errorf("exit = %d, want 1", got.code)
	}
	if !strings.Contains(got.stderr, "denied") {
		t.Errorf("stderr = %q", got.stderr)
	}
	if _, err := os.Stat(h.path); !os.IsNotExist(err) {
		t.Error("a denied login must not write a config file")
	}
}

func TestLoginExpiredExitsOne(t *testing.T) {
	h := newHarness(t)
	h.handle("/api/v1/device/code", 200, deviceCodeReply)
	h.handle("/api/v1/device/token", 400, `{"error":{"code":"expired_token","message":"gone","details":{}}}`)

	got := h.run("login", "--host", h.srv.URL, "--no-browser")
	if got.code != 1 {
		t.Errorf("exit = %d, want 1", got.code)
	}
	if !strings.Contains(got.stderr, "expired") {
		t.Errorf("stderr = %q", got.stderr)
	}
}

// ---- logout ---------------------------------------------------------------

func TestLogoutRevokesThenClears(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk", User: &config.User{}})
	h.handle("/api/v1/sessions/revoke", 204, ``)

	got := h.run("logout")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if len(h.requests) != 1 || h.requests[0].Path != "/api/v1/sessions/revoke" {
		t.Fatalf("requests = %v, want the session revoked server-side", h.paths())
	}
	if h.requests[0].Auth != "Bearer session-token" {
		t.Errorf("revoke must present the token being revoked, got %q", h.requests[0].Auth)
	}

	saved := h.config()
	if saved.Token != "" || saved.User != nil || saved.Org != "" || saved.Project != "" {
		t.Errorf("logout left state behind: %+v", saved)
	}
	if saved.Host != h.srv.URL {
		t.Errorf("host = %q, want the host remembered for the next login", saved.Host)
	}
}

func TestLogoutClearsEvenWhenRevocationFails(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	h.handle("/api/v1/sessions/revoke", 401, `{"error":{"code":"unauthorized","message":"already gone","details":{}}}`)

	got := h.run("logout")
	if got.code != 0 {
		t.Fatalf("exit = %d, want a token the server already rejects to still be cleared: %s", got.code, got.stderr)
	}
	if saved := h.config(); saved.Token != "" {
		t.Errorf("token = %q, want it cleared locally", saved.Token)
	}
	if !strings.Contains(got.stderr, "already invalid") {
		t.Errorf("stderr = %q, want the user told what happened", got.stderr)
	}
}

func TestLogoutWithoutASessionIsANoop(t *testing.T) {
	h := newHarness(t)
	got := h.run("logout", "--host", h.srv.URL)
	if got.code != 0 {
		t.Errorf("exit = %d, want 0", got.code)
	}
	if len(h.requests) != 0 {
		t.Errorf("nothing to revoke, got %v", h.paths())
	}
}

// ---- whoami and orgs ------------------------------------------------------

func TestWhoamiJSON(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "acme", Project: "helpdesk"})
	h.handle("/api/v1/me", 200, `{"user":{"id":"u1","email":"ada@example.com"},
	  "organizations":[{"id":"o2","name":"Acme","slug":"acme","personal":false}]}`)

	got := h.run("whoami", "--json")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	payload := got.json(t)
	if payload["org"] != "acme" || payload["project"] != "helpdesk" {
		t.Errorf("payload = %v, want the active scope reported", payload)
	}
	user := payload["user"].(map[string]any)
	if user["email"] != "ada@example.com" {
		t.Errorf("user = %v", user)
	}
}

func TestOrgsListTable(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{})
	h.handle("/api/v1/orgs", 200, `{"organizations":[
	  {"id":"o1","name":"Ada","slug":null,"personal":true},
	  {"id":"o2","name":"Acme","slug":"acme","personal":false}]}`)

	got := h.run("orgs", "list")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if !strings.Contains(got.stdout, "REF") || !strings.Contains(got.stdout, "personal") {
		t.Errorf("table = %q", got.stdout)
	}
	if !strings.Contains(got.stdout, "acme") {
		t.Errorf("table = %q, want the team slug as its ref", got.stdout)
	}
}

// ---- use ------------------------------------------------------------------

func TestUseVerifiesAndPersists(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{})
	h.handle("/api/v1/orgs/acme", 200, `{"id":"o2","name":"Acme","slug":"acme","personal":false}`)
	h.handle("/api/v1/orgs/acme/projects", 200,
		`{"projects":[{"id":"p1","slug":"helpdesk","description":"Customer support app","timezone":"Etc/UTC","created_at":"","environments":[]}]}`)

	got := h.run("use", "--org", "acme", "--project", "helpdesk")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	saved := h.config()
	if saved.Org != "acme" || saved.Project != "helpdesk" {
		t.Errorf("config = %+v", saved)
	}
}

func TestUseRejectsAnUnknownProject(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	h.handle("/api/v1/orgs/personal", 200, `{"id":"o1","name":"Ada","slug":null,"personal":true}`)
	h.handle("/api/v1/orgs/personal/projects", 200,
		`{"projects":[{"id":"p1","slug":"helpdesk","description":"Customer support app","timezone":"Etc/UTC","created_at":"","environments":[]}]}`)

	got := h.run("use", "--org", "personal", "--project", "typo")
	if got.code != 1 {
		t.Errorf("exit = %d, want 1", got.code)
	}
	if !strings.Contains(got.stderr, "helpdesk") {
		t.Errorf("stderr = %q, want the real project keys listed", got.stderr)
	}
	if saved := h.config(); saved.Project != "" {
		t.Errorf("a rejected project must not be stored, got %q", saved.Project)
	}
}

func TestUseRejectsAnInvisibleOrg(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{})
	h.handle("/api/v1/orgs/someone-else", 404, `{"error":{"code":"not_found","message":"nope","details":{}}}`)

	got := h.run("use", "--org", "someone-else")
	if got.code != 1 {
		t.Errorf("exit = %d, want 1", got.code)
	}
	if !strings.Contains(got.stderr, "visible") {
		t.Errorf("stderr = %q", got.stderr)
	}
}

func TestUseWithNothingToSetIsAUsageError(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	if got := h.run("use"); got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
}

func TestUseChangingOrgForgetsTheProject(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/acme", 200, `{"id":"o2","name":"Acme","slug":"acme","personal":false}`)

	got := h.run("use", "--org", "acme")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if saved := h.config(); saved.Project != "" {
		t.Errorf("project = %q, want the stale pointer dropped with the org change", saved.Project)
	}
}

// ---- projects -------------------------------------------------------------

const projectBody = `{"id":"p1","slug":"helpdesk","description":"Customer support app","timezone":"Etc/UTC",
  "created_at":"2026-09-01T10:00:00Z",
  "environments":[{"id":"e1","slug":"production","name":"Production","protected":true},
                  {"id":"e2","slug":"staging","name":"Staging","protected":false}]}`

func TestProjectsCreate(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	h.handle("/api/v1/orgs/personal/projects", 201, projectBody)

	got := h.run("projects", "create", "helpdesk", "--description", "Customer support app")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	body := h.lastBody()
	if body["key"] != "helpdesk" || body["description"] != "Customer support app" {
		t.Errorf("request body = %v", body)
	}
	if !strings.Contains(got.stdout, "production*") {
		t.Errorf("stdout = %q, want the protected environment marked", got.stdout)
	}
}

func TestProjectsListJSON(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	h.handle("/api/v1/orgs/personal/projects", 200, `{"projects":[`+projectBody+`]}`)

	got := h.run("projects", "list", "--json")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	payload := got.json(t)
	projects, ok := payload["projects"].([]any)
	if !ok || len(projects) != 1 {
		t.Fatalf("payload = %v", payload)
	}
	first := projects[0].(map[string]any)
	if first["slug"] != "helpdesk" {
		t.Errorf("project = %v", first)
	}
}

func TestProjectsListEmptyStillPrintsTheHeader(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	h.handle("/api/v1/orgs/personal/projects", 200, `{"projects":[]}`)

	got := h.run("projects", "list")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if !strings.Contains(got.stdout, "SLUG") {
		t.Errorf("stdout = %q", got.stdout)
	}
	if !strings.Contains(got.stdout, "DESCRIPTION") {
		t.Errorf("stdout = %q", got.stdout)
	}
}

// ---- 409 handling ---------------------------------------------------------

func conflictBody(resource, body string) string {
	return `{"error":{"code":"conflict","message":"already exists","details":{"` + resource + `":` + body + `}}}`
}

func TestConflictPrintsTheExistingResourceAndFails(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	h.handle("/api/v1/orgs/personal/projects", 409, conflictBody("project", projectBody))

	got := h.run("projects", "create", "helpdesk")
	if got.code != 1 {
		t.Errorf("exit = %d, want 1 without --idempotent", got.code)
	}
	if !strings.Contains(got.stdout, "helpdesk") {
		t.Errorf("stdout = %q, want the existing project shown so the script can go on", got.stdout)
	}
	if !strings.Contains(got.stderr, "already exists") {
		t.Errorf("stderr = %q", got.stderr)
	}
}

func TestConflictWithIdempotentSucceeds(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	h.handle("/api/v1/orgs/personal/projects", 409, conflictBody("project", projectBody))

	got := h.run("projects", "create", "helpdesk", "--idempotent")
	if got.code != 0 {
		t.Errorf("exit = %d, want 0 with --idempotent: %s", got.code, got.stderr)
	}
	if !strings.Contains(got.stdout, "helpdesk") {
		t.Errorf("stdout = %q", got.stdout)
	}
}

func TestConflictWithIdempotentAndJSONPrintsTheResource(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	h.handle("/api/v1/orgs/personal/projects", 409, conflictBody("project", projectBody))

	got := h.run("projects", "create", "helpdesk", "--idempotent", "--json")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	payload := got.json(t)
	if payload["slug"] != "helpdesk" || payload["id"] != nil {
		t.Errorf("payload = %v, want the existing project, ready to be piped onward", payload)
	}
}

func TestConflictOnPromptIsAlsoHandled(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts", 409,
		conflictBody("prompt", `{"id":"u1","key":"support_reply","name":"Support reply","kind":"chat",
		  "description":null,"variables":[],"default_params":{},"tags":[],"created_at":""}`))

	got := h.run("prompt", "create", "support_reply", "--idempotent")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if !strings.Contains(got.stdout, "support_reply") {
		t.Errorf("stdout = %q", got.stdout)
	}
}

// ---- prompts ------------------------------------------------------------

func TestPromptCreateSendsSchemaAndParams(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts", 201,
		`{"id":"u1","key":"support_reply","name":"Support reply","kind":"chat",
		  "description":null,"variables":[],"default_params":{},"tags":[],"created_at":""}`)

	schema := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(schema, []byte(`[{"name":"question","type":"string","required":true}]`), 0o600); err != nil {
		t.Fatal(err)
	}

	got := h.run("prompt", "create", "support_reply",
		"--kind", "chat",
		"--variables-file", schema,
		"--default-params", `{"temperature":0.5}`,
		"--tags", "support,ko")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}

	body := h.lastBody()
	if body["kind"] != "chat" {
		t.Errorf("kind = %v", body["kind"])
	}
	params := body["default_params"].(map[string]any)
	if params["temperature"] != 0.5 {
		t.Errorf("default_params = %v", params)
	}
	fields := body["variables"].([]any)
	if len(fields) != 1 || fields[0].(map[string]any)["name"] != "question" {
		t.Errorf("variables = %v", fields)
	}
	tags := body["tags"].([]any)
	if len(tags) != 2 {
		t.Errorf("tags = %v", tags)
	}
}

func TestPromptCreateSendsDecisionKind(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts", 201,
		`{"id":"u1","key":"classify","name":"Classify","kind":"decision",
		  "description":null,"variables":[],"default_params":{},"tags":[],"created_at":""}`)

	got := h.run("prompt", "create", "classify", "--kind", "decision", "--name", "Classify")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	body := h.lastBody()
	if body["kind"] != "decision" || body["key"] != "classify" {
		t.Errorf("body = %v", body)
	}
	if !strings.Contains(got.stdout, "decision") {
		t.Errorf("stdout = %q", got.stdout)
	}
}

func TestPromptCreateRejectsAnUnknownKind(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})

	got := h.run("prompt", "create", "x", "--kind", "vision")
	if got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
	if len(h.requests) != 0 {
		t.Errorf("a bad kind must be caught before any request, got %v", h.paths())
	}
}

func TestPromptCreateRejectsOldKinds(t *testing.T) {
	for _, kind := range []string{"text", "embedding"} {
		t.Run(kind, func(t *testing.T) {
			h := newHarness(t)
			h.login(config.File{Org: "personal", Project: "helpdesk"})

			got := h.run("prompt", "create", "x", "--kind", kind)
			if got.code != 2 {
				t.Errorf("exit = %d, want 2", got.code)
			}
			if len(h.requests) != 0 {
				t.Errorf("a bad kind must be caught before any request, got %v", h.paths())
			}
		})
	}
}

func TestPromptCreateRejectsBadJSONParams(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})

	got := h.run("prompt", "create", "x", "--default-params", "{oops}")
	if got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
}

func TestPromptUpdateSendsOnlyWhatChanged(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply", 200,
		`{"id":"u1","key":"support_reply","name":"Renamed","kind":"chat","description":null,
		  "variables":[],"default_params":{},"tags":[],"created_at":""}`)

	got := h.run("prompt", "update", "support_reply", "--name", "Renamed")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if h.requests[0].Method != http.MethodPatch {
		t.Errorf("method = %s, want PATCH", h.requests[0].Method)
	}
	body := h.lastBody()
	if len(body) != 1 || body["name"] != "Renamed" {
		t.Errorf("body = %v, want only the changed field", body)
	}
}

func TestPromptUpdateWithNoFlagsIsAUsageError(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	if got := h.run("prompt", "update", "support_reply"); got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
}

func TestPromptGetShowsPromptsAndDeployments(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply", 200,
		`{"id":"u1","key":"support_reply","name":"Support reply","kind":"chat","description":null,
		  "variables":[{"name":"question","type":"string","required":true,"description":null}],
		  "default_params":{"temperature":0.5},"tags":[],"created_at":"2026-09-01T10:00:00Z",
		  "versions":[{"id":"v2","number":2,"message":"shorter","detected_variables":[],"created_at":""}],
		  "deployments":[{"id":"d1","revision":"v2026.09.30-3","contract":2,"environment":"production","provider":"openrouter",
		    "model":"openai/gpt-4o-mini","prompt_version_number":2,"params":{"temperature":0.4},"provider_options":{},
		    "created_at":"2026-09-02T11:00:00Z"}]}`)

	got := h.run("prompt", "get", "support_reply")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if !regexp.MustCompile(`production\s+v2\s+v2026\.09\.30-3`).MatchString(got.stdout) {
		t.Errorf("live deployment does not show its contract:\n%s", got.stdout)
	}
	for _, want := range []string{"support_reply", "Variables:", "question", "v2", "production", "openai/gpt-4o-mini"} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("stdout is missing %q:\n%s", want, got.stdout)
		}
	}
}

// ---- prompts --------------------------------------------------------------

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPromptCommitDetectsChatMessages(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/versions", 201,
		`{"id":"v1","prompt_template_id":"p1","number":1,"engine":"liquid","messages":[],"text_template":null,
		  "detected_variables":["question"],"message":"migrated","content_sha256":"x","created_at":""}`)

	file := writeTemp(t, "messages.json",
		`[{"role":"system","content":"You are a friendly support agent for Acme. Answer in two or three sentences; if you are not sure, say so and offer to escalate."},{"role":"user","content":"{{ t }}"}]`)

	got := h.run("prompt", "commit", "support_reply", "--file", file, "--message", "migrated")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	body := h.lastBody()
	msgs, ok := body["messages"].([]any)
	if !ok || len(msgs) != 2 {
		t.Fatalf("messages = %v", body["messages"])
	}
	if _, ok := body["text_template"]; ok {
		t.Errorf("a chat commit must not send text_template: %v", body)
	}
	if body["message"] != "migrated" {
		t.Errorf("commit message = %v", body["message"])
	}
	if !strings.Contains(got.stdout, "v1") {
		t.Errorf("stdout = %q, want the new version number", got.stdout)
	}
}

func TestPromptCommitWrapsPlainTextAsAUserMessage(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/keywords/versions", 201,
		`{"id":"v1","prompt_template_id":"p1","number":1,"engine":"liquid",
		  "messages":[{"role":"user","content":"billing, refund, invoice"}],
		  "text_template":null,"detected_variables":[],"message":null,"content_sha256":"x","created_at":""}`)

	file := writeTemp(t, "template.txt", "billing, refund, invoice")

	got := h.run("prompt", "commit", "keywords", "--file", file)
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	body := h.lastBody()
	msgs, ok := body["messages"].([]any)
	if !ok || len(msgs) != 1 {
		t.Fatalf("messages = %v", body["messages"])
	}
	msg := msgs[0].(map[string]any)
	if msg["role"] != "user" || msg["content"] != "billing, refund, invoice" {
		t.Errorf("message = %v", msg)
	}
	if _, ok := body["text_template"]; ok {
		t.Errorf("a chat-only commit must not send text_template: %v", body)
	}
}

func TestPromptCommitWrapsLiquidAsAUserMessage(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/kw/versions", 201,
		`{"id":"v1","prompt_template_id":"p1","number":1,"engine":"liquid",
		  "messages":[{"role":"user","content":"x"}],
		  "text_template":null,"detected_variables":[],"message":null,"content_sha256":"x","created_at":""}`)

	file := writeTemp(t, "template.txt", "{% for t in question %}{{ t }}\n{% endfor %}")

	got := h.run("prompt", "commit", "kw", "--file", file)
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if _, ok := h.lastBody()["messages"]; !ok {
		t.Errorf("body = %v, want chat messages", h.lastBody())
	}
	if _, ok := h.lastBody()["text_template"]; ok {
		t.Errorf("body = %v, must not send text_template", h.lastBody())
	}
}

func TestPromptCommitRejectsTextFormat(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	file := writeTemp(t, "odd.txt", `[{"role":"system","content":"hi"}]`)

	got := h.run("prompt", "commit", "kw", "--file", file, "--format", "text", "--engine", "raw")
	if got.code != 2 {
		t.Fatalf("exit = %d, want 2: %s", got.code, got.stderr)
	}
	if len(h.requests) != 0 {
		t.Errorf("text format must be caught before any request, got %v", h.paths())
	}
}

func TestPromptCommitRejectsMessageSlotsBeforeHTTP(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	file := writeTemp(t, "messages.json", `{"messages":[{"role":"system","type":"slot","name":"history"}]}`)

	got := h.run("prompt", "commit", "support_reply", "--file", file)
	if got.code != 2 {
		t.Fatalf("exit = %d, want 2: %s", got.code, got.stderr)
	}
	for _, want := range []string{"type \"slot\"", "Message slots are not supported", "compose conversation history in app code"} {
		if !strings.Contains(got.stderr, want) {
			t.Fatalf("stderr = %q, want %q", got.stderr, want)
		}
	}
	if len(h.requests) != 0 {
		t.Errorf("message slots must be caught before any request, got %v", h.paths())
	}
}

func TestPromptCommitDecisionPreservesNativeDecisionJSON(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/classify/versions", 201,
		`{"id":"v1","prompt_template_id":"p1","number":1,"kind":"decision","engine":"liquid",
		  "decision":{"state":{"id":9007199254740993},"questions":{"is_bug":{"type":"noul","instructions":"Is this a bug?"}}},
		  "messages":[],"text_template":null,"detected_variables":["input"],"message":"decision","content_sha256":"x","created_at":""}`)

	file := writeTemp(t, "decision.json", `{"kind":"decision","engine":"liquid","decision":{"state":{"id":9007199254740993},"questions":{"is_bug":{"type":"noul","instructions":"Is this a bug?","criteria":{"0":null,"1":null}}}}}`)

	got := h.run("prompt", "commit", "classify", "--file", file, "--message", "decision", "--json")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if !strings.Contains(h.requests[0].Body, "9007199254740993") {
		t.Fatalf("decision precision changed in request: %s", h.requests[0].Body)
	}
	body := h.lastBody()
	if body["kind"] != "decision" {
		t.Fatalf("body = %v", body)
	}
	if _, ok := body["messages"]; ok {
		t.Errorf("decision commits must not send messages: %v", body)
	}
	if !strings.Contains(got.stdout, `"kind": "decision"`) || !strings.Contains(got.stdout, "9007199254740993") {
		t.Errorf("stdout lost decision fields or precision: %s", got.stdout)
	}
}

func TestPromptCommitRejectsMalformedDecisionBeforeHTTP(t *testing.T) {
	for _, content := range []string{
		`{"kind":"decision","decision":`,
		`{"kind":"decision"}`,
		`{"kind":"decision","decision":[]}`,
		`{"kind":"decision","decision":{"state":"{{ input }}","questions":{}}}`,
		`{"kind":"decision","decision":{"state":"{{ input }}","questions":{"ok":{"type":"noul"}}},"messages":[{"role":"user","content":"x"}]}`,
		`{"kind":"chat","decision":{"state":"{{ input }}","questions":{"ok":{"type":"noul"}}}}`,
	} {
		t.Run(content, func(t *testing.T) {
			h := newHarness(t)
			h.login(config.File{Org: "personal", Project: "helpdesk"})
			file := writeTemp(t, "bad-decision.json", content)
			got := h.run("prompt", "commit", "classify", "--file", file)
			if got.code != 2 {
				t.Fatalf("exit = %d, want 2: %s", got.code, got.stderr)
			}
			if len(h.requests) != 0 {
				t.Fatalf("malformed decision should fail before HTTP, got %v", h.paths())
			}
		})
	}
}

func TestPromptCommitWithoutAFileIsAUsageError(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	if got := h.run("prompt", "commit", "uc"); got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
}

func TestPromptCommitMissingFileFails(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	got := h.run("prompt", "commit", "uc", "--file", "/nope/absent.json")
	if got.code != 1 {
		t.Errorf("exit = %d, want 1", got.code)
	}
}

// ---- models ---------------------------------------------------------------

func TestModelsRegister(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/models", 201,
		`{"id":"m1","provider":"openrouter","model":"google/gemini-3.8-flash",
		  "display_name":"GPT-4o-mini","metadata":{},"provider_options":{},
		  "pricing":{"input_per_m":0.15,"output_per_m":0.6,"currency":"USD","unit":"token"},
		  "context_length":128000,"capabilities":["tools"],"status":"active","created_at":""}`)

	got := h.run("models", "register", "google/gemini-3.8-flash")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	body := h.lastBody()
	if len(body) != 2 || body["provider"] != "openrouter" || body["model"] != "google/gemini-3.8-flash" {
		t.Errorf("body = %v, want provider and model so the server can enrich it", body)
	}
	if !strings.Contains(got.stdout, "google/gemini-3.8-flash") || strings.Contains(got.stdout, "Catalog id") {
		t.Errorf("stdout = %q, want a readable model without a catalog id", got.stdout)
	}
}

func TestModelsRegisterJSONPreservesReadableModelResponse(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/models", 201,
		`{"id":"m1","provider":"openrouter","model":"google/gemini-3.8-flash",
		  "display_name":"Gemini Flash","metadata":{},"provider_options":{},"pricing":null,
		  "context_length":0,"capabilities":[],"status":"active","created_at":""}`)

	got := h.run("models", "register", "google/gemini-3.8-flash", "--json")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	payload := got.json(t)
	if payload["model"] != "google/gemini-3.8-flash" {
		t.Errorf("payload = %v, want server response provider name under model", payload)
	}
	if _, ok := payload["model_id"]; ok {
		t.Errorf("payload = %v, must not expose the retired model_id field", payload)
	}
}

func TestModelsRegisterRejectsUUIDModelBeforeHTTP(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	got := h.run("models", "register", "11111111-1111-4111-8111-111111111111")
	if got.code != 2 {
		t.Fatalf("exit = %d, want 2: %s", got.code, got.stderr)
	}
	if len(h.requests) != 0 {
		t.Errorf("UUID model should fail before HTTP, got %v", h.paths())
	}
}

func TestModelsListJSON(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/models", 200,
		`{"models":[{"id":"m1","provider":"openrouter","model":"openai/gpt-4o-mini",
		  "display_name":"GPT-4o-mini","metadata":{},"provider_options":{},"pricing":null,
		  "context_length":0,"capabilities":[],"status":"active","created_at":""}]}`)

	got := h.run("models", "list", "--json")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	models := got.json(t)["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("models = %v", models)
	}
	first := models[0].(map[string]any)
	if first["model"] != "openai/gpt-4o-mini" {
		t.Errorf("model payload = %v, want provider name in model", first)
	}
	if _, ok := first["model_id"]; ok {
		t.Errorf("model payload = %v, must not expose the retired model_id field", first)
	}
}

// ---- deploy ---------------------------------------------------------------

const deployReply = `{"id":"d1","revision":"v2026.09.30-4","environment":"production","provider":"openrouter",
  "model_id":"m1","model":"google/gemini-3.8-flash","prompt_version_number":2,
  "template_pins":{"default":"v2"},"params":{"temperature":0.4},"provider_options":{},
  "created_at":"2026-09-02T12:00:00Z"}`

func TestDeploySendsReadableProviderModelAndVersion(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/deployments", 201, deployReply)

	got := h.run("deploy", "support_reply",
		"--environment", "production",
		"--provider", "openrouter",
		"--model", "google/gemini-3.8-flash",
		"--version", "2",
		"--params", `{"temperature":0.4}`)
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	body := h.lastBody()
	if body["provider"] != "openrouter" || body["model"] != "google/gemini-3.8-flash" || body["prompt_version"] != float64(2) {
		t.Errorf("body = %v", body)
	}
	for _, retired := range []string{"model_id", "prompt_version_id", "template_pins"} {
		if _, ok := body[retired]; ok {
			t.Errorf("%s must not be sent: %v", retired, body)
		}
	}
	if body["params"].(map[string]any)["temperature"] != 0.4 {
		t.Errorf("params = %v", body["params"])
	}
}

func TestDeployRejectsModelUUIDBeforeHTTP(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})

	got := h.run("deploy", "support_reply", "--model", "11111111-1111-4111-8111-111111111111")
	if got.code != 2 {
		t.Fatalf("exit = %d, want 2: %s", got.code, got.stderr)
	}
	if len(h.requests) != 0 {
		t.Fatalf("UUID model should fail before HTTP, got %v", h.paths())
	}
}

func TestDeployVersionNumberDoesNotFetchPrompt(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/deployments", 201, deployReply)

	got := h.run("deploy", "support_reply",
		"--model", "google/gemini-3.8-flash",
		"--version", "1")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if len(h.requests) != 1 {
		t.Errorf("requests = %v, want no prompt lookup", h.paths())
	}
	if got := h.lastBody()["prompt_version"]; got != float64(1) {
		t.Errorf("prompt_version = %v, want readable version number", got)
	}
}

func TestDeployRejectsUUIDVersionBeforeHTTP(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})

	got := h.run("deploy", "support_reply",
		"--model", "google/gemini-3.8-flash",
		"--version", "22222222-2222-4222-8222-222222222222")
	if got.code != 2 {
		t.Fatalf("exit = %d, want 2: %s", got.code, got.stderr)
	}
	if len(h.requests) != 0 {
		t.Errorf("UUID version should fail before HTTP, got %v", h.paths())
	}
}

func TestDeployLatestVersionLeavesSelectionToServer(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/deployments", 201, deployReply)

	got := h.run("deploy", "support_reply",
		"--model", "google/gemini-3.8-flash",
		"--version", "latest")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if len(h.requests) != 1 {
		t.Errorf("requests = %v, want no prompt fetch for latest", h.paths())
	}
	if _, ok := h.lastBody()["prompt_version"]; ok {
		t.Errorf("latest is represented by omission, body = %v", h.lastBody())
	}
}

func TestDeployRejectsAMalformedVersion(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})

	got := h.run("deploy", "support_reply", "--model", "m", "--version", "default")
	if got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
	if !strings.Contains(got.stderr, "--version") {
		t.Errorf("stderr = %q", got.stderr)
	}
}

func TestDeployWithoutAModelIsAUsageError(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	got := h.run("deploy", "support_reply")
	if got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
	if len(h.requests) != 0 {
		t.Errorf("nothing should reach the server, got %v", h.paths())
	}
}

func TestDeployJSON(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/deployments", 201, deployReply)

	got := h.run("deploy", "support_reply", "--model", "google/gemini-3.8-flash", "--json")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	payload := got.json(t)
	if payload["revision"] != "v2026.09.30-4" {
		t.Errorf("payload = %v", payload)
	}
	if payload["model_id"] != nil || payload["model"] != "google/gemini-3.8-flash" {
		t.Errorf("payload = %v, want readable provider model without private identity", payload)
	}
	if _, ok := payload["template_pins"]; ok {
		t.Errorf("private template pins leaked: %v", payload["template_pins"])
	}
	if payload["prompt_version_number"] != float64(2) || payload["provider"] != "openrouter" {
		t.Errorf("payload = %v, want readable response pins preserved", payload)
	}
}

func TestDeployContractFlags(t *testing.T) {
	for _, tc := range []struct {
		args        []string
		contract    any
		newContract any
	}{
		{nil, nil, nil},
		{[]string{"--contract", "2"}, float64(2), nil},
		{[]string{"--new-contract"}, nil, true},
	} {
		h := newHarness(t)
		h.login(config.File{Org: "personal", Project: "helpdesk"})
		h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/deployments", 201,
			`{"revision":"v2026.12.08-1","contract":2,"environment":"staging"}`)

		got := h.run(append([]string{"deploy", "support_reply", "--model", "m"}, tc.args...)...)
		if got.code != 0 {
			t.Fatalf("%v: exit = %d: %s", tc.args, got.code, got.stderr)
		}
		body := h.lastBody()
		if body["contract"] != tc.contract || body["new_contract"] != tc.newContract {
			t.Errorf("%v: body = %v", tc.args, body)
		}
		if !regexp.MustCompile(`Contract\s+v2\n`).MatchString(got.stdout) {
			t.Errorf("%v: stdout = %s", tc.args, got.stdout)
		}
	}
}

func TestDeployRejectsBadContractFlagsBeforeHTTP(t *testing.T) {
	for _, args := range [][]string{
		{"--contract", "0"},
		{"--contract", "-1"},
		{"--contract", "two"},
		{"--contract", "2", "--new-contract"},
	} {
		h := newHarness(t)
		h.login(config.File{Org: "personal", Project: "helpdesk"})
		got := h.run(append([]string{"deploy", "support_reply", "--model", "m"}, args...)...)
		if got.code != 2 || len(h.requests) != 0 {
			t.Errorf("%v = %+v, requests = %v", args, got, h.paths())
		}
	}
}

// ---- deployments and rollback ---------------------------------------------

const deploymentsRoute = "/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/deployments"

const contractsReply = `"contracts":[{"version":1,"retired_at":"2026-12-08T09:00:00Z"},{"version":2,"retired_at":null}]`

func TestDeploymentsListShowsContractsAndRetirement(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle(deploymentsRoute, 200,
		`{`+contractsReply+`,"deployments":[{"revision":"v2026.12.08-1","contract":2,"environment":"production"}]}`)

	got := h.run("deployments", "list", "support_reply")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	for _, want := range []string{`CONTRACT`, `production\s+v2\s`, `Retired contracts`, `v1\s+retired 2026-12-08 09:00Z`} {
		if !regexp.MustCompile(want).MatchString(got.stdout) {
			t.Errorf("stdout is missing %q:\n%s", want, got.stdout)
		}
	}

	got = h.run("deployments", "list", "support_reply", "--contract", "2")
	if got.code != 0 || strings.Contains(got.stdout, "Retired contracts") {
		t.Errorf("filtered result = %+v", got)
	}
	if q := h.requests[len(h.requests)-1].Query; q != "contract=2" {
		t.Errorf("query = %q", q)
	}

	got = h.run("deployments", "list", "support_reply", "--json")
	if got.code != 0 || len(got.json(t)["contracts"].([]any)) != 2 {
		t.Errorf("JSON result = %+v", got)
	}
}

func TestDeploymentsHistoryMarksRetiredContracts(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handleFunc(deploymentsRoute, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("environment") == "" {
			io.WriteString(w, `{`+contractsReply+`,"deployments":[]}`)
			return
		}
		io.WriteString(w, `{"deployments":[{"revision":"v2026.12.08-1","contract":1,"environment":"staging"}]}`)
	})

	got := h.run("deployments", "list", "support_reply", "--environment", "staging", "--contract", "1")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if !regexp.MustCompile(`staging\s+v1 \(retired\)\s+v2026\.12\.08-1`).MatchString(got.stdout) {
		t.Errorf("stdout = %s", got.stdout)
	}
	if len(h.requests) != 2 || h.requests[0].Query != "contract=1&environment=staging" || h.requests[1].Query != "contract=1" {
		t.Errorf("requests = %+v", h.requests)
	}
}

func TestDeploymentsListRejectsBadContractBeforeHTTP(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	got := h.run("deployments", "list", "support_reply", "--contract", "0")
	if got.code != 2 || len(h.requests) != 0 {
		t.Errorf("result = %+v, requests = %v", got, h.paths())
	}
}

func TestDeploymentsListLive(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/deployments", 200,
		`{"deployments":[`+deployReply+`]}`)

	got := h.run("deployments", "list", "support_reply")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if h.requests[0].Query != "" {
		t.Errorf("query = %q, want none without --environment", h.requests[0].Query)
	}
	if !strings.Contains(got.stdout, "production") {
		t.Errorf("stdout = %q", got.stdout)
	}
}

func TestDeploymentsListHistory(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/deployments", 200,
		`{"deployments":[]}`)

	got := h.run("deployments", "list", "support_reply", "--environment", "staging")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if h.requests[0].Query != "environment=staging" {
		t.Errorf("query = %q", h.requests[0].Query)
	}
	if strings.Contains(got.stdout, "Retired contracts") {
		t.Errorf("stdout = %q", got.stdout)
	}
}

func TestRollback(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/deployments/rollback", 200, deployReply)

	got := h.run("rollback", "support_reply", "--environment", "production", "--revision", "v2026.09.30-2")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	body := h.lastBody()
	if body["revision"] != "v2026.09.30-2" || body["environment"] != "production" {
		t.Errorf("body = %v", body)
	}
	if !strings.Contains(got.stdout, "restored from v2026.09.30-2") {
		t.Errorf("stdout = %q, want it clear that a new revision was made", got.stdout)
	}
}

func TestPromoteSendsReadableRevisionFields(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/deployments/promote", 200, deployReply)

	got := h.run("promote", "support_reply",
		"--environment", "production",
		"--source-environment", "staging",
		"--revision", "v2026.09.30-3")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	body := h.lastBody()
	if body["environment"] != "production" || body["source_environment"] != "staging" || body["revision"] != "v2026.09.30-3" {
		t.Errorf("body = %v", body)
	}
	if !strings.Contains(got.stdout, "promoted from staging v2026.09.30-3") {
		t.Errorf("stdout = %q", got.stdout)
	}
}

func TestPromoteRejectsUUIDRevisionBeforeHTTP(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	got := h.run("promote", "support_reply",
		"--environment", "production",
		"--source-environment", "staging",
		"--revision", "22222222-2222-4222-8222-222222222222")
	if got.code != 2 {
		t.Fatalf("exit = %d, want 2: %s", got.code, got.stderr)
	}
	if len(h.requests) != 0 {
		t.Errorf("UUID revision should fail before HTTP, got %v", h.paths())
	}
}

func TestRollbackWithoutRevisionIsAUsageError(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	if got := h.run("rollback", "support_reply"); got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
}

func TestRollbackRejectsNumericRevision(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	if got := h.run("rollback", "support_reply", "--revision", "2"); got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
}

func TestRollbackSurfacesAvailableRevisions(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/prompts/support_reply/deployments/rollback", 404,
		`{"error":{"code":"not_found","message":"no such revision","details":{"available_revisions":["v2026.09.30-1","v2026.09.30-2","v2026.09.30-3"]}}}`)

	got := h.run("rollback", "support_reply", "--revision", "v2026.09.30-9")
	if got.code != 1 {
		t.Errorf("exit = %d, want 1", got.code)
	}
	if !strings.Contains(got.stderr, "v2026.09.30-1, v2026.09.30-2, v2026.09.30-3") {
		t.Errorf("stderr = %q, want the revisions that do exist", got.stderr)
	}
}

// ---- keys -----------------------------------------------------------------

const apiKeyReply = `{"id":"k1","name":"Helpdesk server","key_prefix":"ptn_helpdesk_a",
  "scopes":["read","logs"],"last_used_at":null,"created_at":"2026-09-01T10:00:00Z",
  "key":"ptn_helpdesk_a1b2c3d4"}`

func TestAPIKeysIssueShowsTheSecretOnce(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/api-keys", 201, apiKeyReply)

	got := h.run("api-keys", "issue", "--name", "Helpdesk server", "--scopes", "read,logs")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if !strings.Contains(got.stdout, "ptn_helpdesk_a1b2c3d4") {
		t.Errorf("stdout = %q, want the raw key", got.stdout)
	}
	if !strings.Contains(got.stdout, "only time") {
		t.Errorf("stdout = %q, want the one-shot warning", got.stdout)
	}
	body := h.lastBody()
	scopes := body["scopes"].([]any)
	if len(scopes) != 2 {
		t.Errorf("scopes = %v", scopes)
	}
}

func TestAPIKeysIssueQuietPrintsOnlyTheKey(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/api-keys", 201, apiKeyReply)

	got := h.run("api-keys", "issue", "--quiet")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if strings.TrimSpace(got.stdout) != "ptn_helpdesk_a1b2c3d4" {
		t.Errorf("stdout = %q, want exactly the key for KEY=$(…)", got.stdout)
	}
}

func TestAPIKeysList(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal", Project: "helpdesk"})
	h.handle("/api/v1/orgs/personal/projects/helpdesk/api-keys", 200,
		`{"api_keys":[{"id":"k1","name":"Helpdesk server","key_prefix":"ptn_helpdesk_a",
		  "scopes":["read","logs"],"last_used_at":null,"created_at":"2026-09-01T10:00:00Z"}]}`)

	got := h.run("api-keys", "list")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if !strings.Contains(got.stdout, "ptn_helpdesk_a…") {
		t.Errorf("stdout = %q, want the prefix marked as truncated", got.stdout)
	}
}

// ---- provider key ---------------------------------------------------------

func TestProviderKeyStatusDisconnected(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "acme"})
	h.handle("/api/v1/orgs/acme/provider-key", 200, `{"connected":false,"provider":"openrouter"}`)

	got := h.run("provider-key", "status")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if !strings.Contains(got.stdout, "no") {
		t.Errorf("stdout = %q", got.stdout)
	}
}

func TestProviderKeySetFromFlag(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "acme"})
	h.handle("/api/v1/orgs/acme/provider-key", 201,
		`{"connected":true,"id":"pk1","provider":"openrouter","label":"default",
		  "hint":"sk-or-v1-••••4Xa2","last_used_at":null,"created_at":""}`)

	got := h.run("provider-key", "set", "--secret", "sk-or-v1-secret")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if body := h.lastBody(); body["secret"] != "sk-or-v1-secret" {
		t.Errorf("body = %v", body)
	}
	if strings.Contains(got.stdout, "sk-or-v1-secret") {
		t.Error("the secret must never be echoed back")
	}
}

func TestProviderKeySetFromEnvironment(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "acme"})
	t.Setenv("PTN_OPENROUTER_KEY", "sk-or-v1-from-env")
	h.handle("/api/v1/orgs/acme/provider-key", 201,
		`{"connected":true,"id":"pk1","provider":"openrouter","label":"default","hint":"x","created_at":""}`)

	got := h.run("provider-key", "set")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if body := h.lastBody(); body["secret"] != "sk-or-v1-from-env" {
		t.Errorf("body = %v", body)
	}
}

func TestProviderKeySetFromStdin(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "acme"})
	h.stdin = strings.NewReader("sk-or-v1-typed\n")
	h.handle("/api/v1/orgs/acme/provider-key", 201,
		`{"connected":true,"id":"pk1","provider":"openrouter","label":"default","hint":"x","created_at":""}`)

	got := h.run("provider-key", "set")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if body := h.lastBody(); body["secret"] != "sk-or-v1-typed" {
		t.Errorf("body = %v", body)
	}
}

func TestProviderKeySetWithNoSecretAnywhereIsAUsageError(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "acme"})
	h.stdin = strings.NewReader("\n")

	got := h.run("provider-key", "set")
	if got.code != 2 {
		t.Errorf("exit = %d, want 2", got.code)
	}
	if len(h.requests) != 0 {
		t.Errorf("an empty secret must not be sent, got %v", h.paths())
	}
}

func TestProviderKeyConflictPointsAtTheConsole(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "acme"})
	h.handle("/api/v1/orgs/acme/provider-key", 409, conflictBody("provider_key",
		`{"connected":true,"id":"pk1","provider":"openrouter","label":"default","hint":"sk-or-v1-••••4Xa2","created_at":""}`))

	got := h.run("provider-key", "set", "--secret", "sk-or-v1-new")
	if got.code != 1 {
		t.Errorf("exit = %d, want 1", got.code)
	}
	if !strings.Contains(got.stderr, "settings?tab=providers") {
		t.Errorf("stderr = %q, want the replacement path spelled out", got.stderr)
	}
}

// ---- global behaviour -----------------------------------------------------

func TestJSONOutputIsExactlyOneDocumentOnStdout(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "personal"})
	h.handle("/api/v1/orgs/personal/projects", 200, `{"projects":[`+projectBody+`]}`)

	got := h.run("projects", "list", "--json")
	dec := json.NewDecoder(strings.NewReader(got.stdout))
	var first any
	if err := dec.Decode(&first); err != nil {
		t.Fatalf("stdout is not JSON: %v", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		t.Errorf("stdout carries more than one document (err = %v)", err)
	}
}

func TestVersionFlag(t *testing.T) {
	h := newHarness(t)
	got := h.run("--version")
	if got.code != 0 {
		t.Errorf("exit = %d", got.code)
	}
	if !strings.Contains(got.stdout, meta.Version) {
		t.Errorf("stdout = %q", got.stdout)
	}
}

func TestHelpExitsZero(t *testing.T) {
	h := newHarness(t)
	got := h.run("--help")
	if got.code != 0 {
		t.Errorf("exit = %d", got.code)
	}
	for _, want := range []string{"login", "deploy", "provider-key", "--json"} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("help is missing %q", want)
		}
	}
}

func TestUseProjectAloneRespectsAnEnvironmentOrg(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{})
	t.Setenv("PTN_ORG", "acme")
	h.handle("/api/v1/orgs/acme/projects", 200,
		`{"projects":[{"id":"p1","slug":"helpdesk","description":"Customer support app","timezone":"Etc/UTC","created_at":"","environments":[]}]}`)

	got := h.run("use", "--project", "helpdesk")
	if got.code != 0 {
		t.Fatalf("exit = %d: %s", got.code, got.stderr)
	}
	if saved := h.config(); saved.Project != "helpdesk" {
		t.Errorf("project = %q", saved.Project)
	}
}

func TestProviderKeySetWithClosedStdinIsAUsageError(t *testing.T) {
	h := newHarness(t)
	h.login(config.File{Org: "acme"})
	h.stdin = strings.NewReader("") // nothing piped in at all

	got := h.run("provider-key", "set")
	if got.code != 2 {
		t.Errorf("exit = %d, want 2 — closed input is a missing value, not a read failure", got.code)
	}
	if !strings.Contains(got.stderr, "PTN_OPENROUTER_KEY") {
		t.Errorf("stderr = %q, want the ways to supply it", got.stderr)
	}
}
