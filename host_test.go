package fab

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSlackLocalIntakeIsCreateOnly(t *testing.T) {
	r := &Runner{Store: openTestStore(t)}
	ctx := t.Context()
	dir, err := os.MkdirTemp("/tmp", "fab-slack-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(dir) })
	socket := filepath.Join(dir, "slack.sock")
	stop, err := ServeSlackIntake(socket, r)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	info, err := os.Stat(socket)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("socket mode = %v", info.Mode())
	}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
	defer client.CloseIdleConnections()
	send := func(body, origin string, want int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "POST", "http://fab/v1/slack/events", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("Slack socket status %d, want %d", resp.StatusCode, want)
		}
	}
	event := `{"id":"event-1","kind":"owner_mention","text":"A Slack mention","url":"https://app.slack.com/archives/C123/p10000"}`
	send(event, "https://elsewhere.example", http.StatusForbidden)
	send(event, "", http.StatusNoContent)
	send(strings.ReplaceAll(event, "A Slack mention", "Edited in Slack"), "", http.StatusNoContent)
	n, _, err := r.Store.Note(ctx, "inbox/slack/event-1")
	if err != nil || n.Rev != 1 || !strings.Contains(n.Text, "A Slack mention") {
		t.Fatalf("expected one intake revision, got %+v: %v", n, err)
	}
	index, err := r.Store.NoteIndex(ctx)
	if err != nil || !index.Ready(n.ID) {
		t.Fatalf("expected intake in the ready queue: %v", err)
	}
	workstreams, err := r.Store.Workstreams(ctx)
	if err != nil || len(workstreams) > 0 {
		t.Fatalf("intake must wait for the owner: %v, %v", workstreams, err)
	}
}

func TestTailnetHandlerRequiresOwner(t *testing.T) {
	const host = "host.example.ts.net:8444"
	h, err := TailnetHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), host, "owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		remote, host, login string
		want                int
	}{
		{"127.0.0.1:4321", host, "owner@example.test", 204},
		{"127.0.0.1:4321", host, "", 403},
		{"127.0.0.1:4321", host, "someone@example.test", 403},
		{"192.0.2.20:4321", host, "owner@example.test", 403},
		{"127.0.0.1:4321", "wrong.example.net", "owner@example.test", 403},
	} {
		req := httptest.NewRequest("GET", "https://"+tc.host, nil)
		req.RemoteAddr = tc.remote
		if tc.login != "" {
			req.Header.Set("Tailscale-User-Login", tc.login)
		}
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != tc.want {
			t.Fatalf("%+v: got %d", tc, res.Code)
		}
	}
}

func TestTailnetHandlerAllowsOnlyConfiguredDevice(t *testing.T) {
	const host = "host.example.ts.net:8444"
	h, err := TailnetHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), host, "owner@example.test", "100.64.0.42", "fd7a:115c:a1e0::42")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		peer, login, funnel string
		want                int
	}{
		{"100.64.0.42", "owner@example.test", "", 204},
		{"fd7a:115c:a1e0::42", "owner@example.test", "", 204},
		{"100.64.0.43", "owner@example.test", "", 403},
		{"100.64.0.42", "other@example.test", "", 403},
		{"100.64.0.42", "owner@example.test", "?1", 403},
		{"100.64.0.42, 100.64.0.43", "owner@example.test", "", 403},
		{"", "owner@example.test", "", 403},
	} {
		req := httptest.NewRequest("GET", "https://"+host, nil)
		req.RemoteAddr = "127.0.0.1:4321"
		req.Header.Set("Tailscale-User-Login", tc.login)
		req.Header.Set("X-Forwarded-For", tc.peer)
		if tc.funnel != "" {
			req.Header.Set("Tailscale-Funnel-Request", tc.funnel)
		}
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != tc.want {
			t.Fatalf("%+v: got %d", tc, res.Code)
		}
	}
}

func TestPhoneQRIsLocalAndUsesConfiguredURL(t *testing.T) {
	base := Handler(openTestStore(t), nil)
	local, err := PhoneQR(base, "host.example.ts.net:8444")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "http://localhost/v1/phone?url=https://other.example", nil)
	req.RemoteAddr = "127.0.0.1:4321"
	resp := httptest.NewRecorder()
	local.ServeHTTP(resp, req)
	var data struct{ URL, QR string }
	if err := json.Unmarshal(resp.Body.Bytes(), &data); err != nil || data.URL != "https://host.example.ts.net:8444/" || resp.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("invalid local phone payload: %v, %s", err, data.URL)
	}
	src := base64.NewDecoder(base64.StdEncoding, strings.NewReader(strings.TrimPrefix(data.QR, "data:image/png;base64,")))
	if info, err := png.DecodeConfig(src); err != nil || info.Width != 216 || info.Height != 216 {
		t.Fatalf("invalid PNG: %+v, %v", info, err)
	}
	for _, handler := range []http.Handler{local, base} {
		req.RemoteAddr = "100.64.0.42:4321"
		resp = httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if strings.TrimSpace(resp.Body.String()) != "null" {
			t.Fatal("remote request should not see the phone payload")
		}
	}
}

func TestSubscriptionScopeUsesOAuthConfig(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "oauth.toml")
	config := `[llm]
default_provider = 'openai-codex'
[llm.providers.openai-codex]
enabled = true
auth_type = 'oauth'
auth_token = 'fixture'
`
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	scopes := map[string]string{"dev": "/unavailable.toml", "dev/work": path}
	env := []string{"OPENAI_API_KEY=fixture", "GEMINI_MODEL=fixture", "DAGGER_CONFIG=wrong", "PATH=/bin"}
	got, err := subscriptionEnv(env, scopes, "dev/work/task", workspace)
	if err != nil || !slices.Equal(got, []string{"PATH=/bin", "DAGGER_CONFIG=" + path}) {
		t.Fatalf("wrong scope environment: %v, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(workspace, ".env"), []byte("export ANTHROPIC_MODEL = example\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := subscriptionEnv(env, scopes, "dev/work/task", workspace); err == nil {
		t.Fatal("accepted an environment file that can override the selected subscription")
	}
}

type hostRoundTripFunc func(*http.Request) (*http.Response, error)

func (f hostRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestLinearIntakePaginatesAndPreservesScope(t *testing.T) {
	var pages int
	var backlogPages int
	var broken bool
	h := hostHTTP{client: &http.Client{Transport: hostRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "lin_api_fixture" {
			t.Fatal("Linear authentication header is missing")
		}
		var in struct {
			Query     string
			Variables struct {
				Filter   json.RawMessage
				After    *string
				Archived bool
			}
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			t.Fatal(err)
		}
		body := `{"data":{"viewer":{"id":"viewer"}}}`
		switch {
		case strings.Contains(in.Query, "issues("):
			if strings.Contains(string(in.Variables.Filter), `"eq":"backlog"`) {
				if in.Variables.Archived || string(in.Variables.Filter) != `{"state":{"type":{"eq":"backlog"}},"team":{"key":{"in":["TEAM"]}}}` {
					t.Fatalf("unexpected backlog filter: %s", in.Variables.Filter)
				}
				backlogPages++
				if in.Variables.After == nil {
					body = `{"data":{"connection":{"nodes":[{"id":"id-3","identifier":"TEAM-3","title":"Unassigned backlog","url":"https://linear.app/example/issue/TEAM-3","team":{"id":"team"},"state":{"name":"Icebox","type":"backlog"},"description":"Unassigned source"}],"pageInfo":{"endCursor":"backlog-page","hasNextPage":true}}}}`
				} else {
					if *in.Variables.After != "backlog-page" {
						t.Fatal("backlog page did not use its cursor")
					}
					body = `{"data":{"connection":{"nodes":[{"id":"id-4","identifier":"TEAM-4","title":"Assigned backlog","url":"https://linear.app/example/issue/TEAM-4","team":{"id":"team"},"state":{"name":"Backlog","type":"backlog"},"assignee":{"name":"Teammate"}}],"pageInfo":{}}}}`
				}
				break
			}
			if strings.Contains(string(in.Variables.Filter), `"id":{"in":["id-1"]}`) {
				if !in.Variables.Archived {
					t.Fatal("linked workstreams should include archived Linear issues")
				}
				body = `{"data":{"connection":{"nodes":[{"id":"id-1","identifier":"TEAM-1","title":"First","url":"https://linear.app/example/issue/TEAM-1","state":{"name":"Done"},"project":{"id":"proj"},"team":{"id":"team"}}],"pageInfo":{}}}}`
				break
			}
			pages++
			if in.Variables.Archived {
				t.Fatal("intake should exclude archived Linear issues")
			}
			if !strings.Contains(string(in.Variables.Filter), `"or":[{"assignee":{"id":{"eq":"viewer"}}},{"labels":{"name":{"eq":"Eligible"}},"team":{"key":{"in":["TEAM"]}}}]`) {
				t.Fatalf("unexpected Linear filter: %s", in.Variables.Filter)
			}
			if in.Variables.After == nil {
				body = `{"data":{"connection":{"nodes":[{"id":"id-1","identifier":"TEAM-1","title":"First","url":"https://linear.app/example/issue/TEAM-1","project":{"id":"proj"},"team":{"id":"team"},"description":"Private source"}],"pageInfo":{"endCursor":"cursor1","hasNextPage":true}}}}`
				if broken {
					body = `{"data":{"connection":{"nodes":[],"pageInfo":{"endCursor":"cursor1","hasNextPage":true}}}}`
				}
			} else {
				if *in.Variables.After != "cursor1" {
					t.Fatal("second page did not use the returned cursor")
				}
				body = `{"data":{"connection":{"nodes":[{"id":"id-2","identifier":"TEAM-2","title":"Second","url":"https://linear.app/example/issue/TEAM-2"}],"pageInfo":{}}}}`
			}
		case strings.Contains(in.Query, "FabInitiatives"):
			body = `{"data":{"connection":{"nodes":[{"id":"init","name":"Pilot","leadTeam":{"id":"team"}},{"id":"parent","name":"Platform"}],"pageInfo":{}}}}`
			if broken {
				body = `{"data":{"connection":{"nodes":[],"pageInfo":{}}},"errors":[{"message":"partial"}]}`
			}
		case strings.Contains(in.Query, "FabTeams"):
			body = `{"data":{"connection":{"nodes":[{"id":"team","name":"Pilot Team","key":"TEAM"}],"pageInfo":{}}}}`
		case strings.Contains(in.Query, "FabProjects"):
			body = `{"data":{"connection":{"nodes":[{"id":"proj","name":"Delivery","url":"https://linear.app/example/project/delivery","teams":{"nodes":[{"id":"team"}],"pageInfo":{"hasNextPage":true}}}],"pageInfo":{}}}}`
		case strings.Contains(in.Query, "FabProjectTeams"):
			body = `{"data":{"project":{"connection":{"nodes":[{"id":"team"},{"id":"second-team"}],"pageInfo":{}}}}}`
		case strings.Contains(in.Query, "FabInitiativeProjects"):
			body = `{"data":{"connection":{"nodes":[{"initiative":{"id":"init"},"project":{"id":"proj"}},{"initiative":{"id":"parent"},"project":{"id":"proj"}}],"pageInfo":{}}}}`
		default:
			if !strings.Contains(in.Query, "viewer") {
				t.Fatal("unexpected GraphQL query")
			}
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
	r := &Runner{Store: openTestStore(t)}
	ctx := t.Context()
	cfg := LinearConfig{APIKey: "lin_api_fixture", Teams: []string{"TEAM"}, Label: "Eligible", BacklogTeams: []string{"team"}}
	if err := h.pollLinear(ctx, r, cfg); err != nil {
		t.Fatal(err)
	}
	index, err := r.Store.NoteIndex(ctx)
	if err != nil || pages != 2 || backlogPages != 2 || !index.Ready("inbox/linear/id-1") || !index.Ready("inbox/linear/id-2") {
		t.Fatalf("expected both pages in the ready queue: %v", err)
	}
	handler := Handler(r.Store, r)
	fetch := func() linearCatalog {
		t.Helper()
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, httptest.NewRequest("GET", "/v1/linear", nil))
		var result struct {
			Enabled bool
			Catalog linearCatalog
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &result); resp.Code != 200 || err != nil || !result.Enabled {
			t.Fatalf("catalog response %d: %s, %v", resp.Code, resp.Body, err)
		}
		return result.Catalog
	}
	initial := fetch()
	project, issue := initial.Projects[0], initial.Issues[0]
	if len(project.Initiatives) != 2 || len(project.Teams) != 2 || issue.Ready == nil || issue.Project.ID != project.ID {
		t.Fatalf("catalog links or ready task missing: %+v %+v", project, issue)
	}
	if len(initial.Issues) != 4 || initial.Issues[2].Ready != nil || initial.Issues[2].Note != "" || len(index.Notes) != 2 {
		t.Fatalf("backlog should be visible without importing tasks: %+v", initial.Issues)
	}
	backlog := func(path string) *httptest.ResponseRecorder {
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, httptest.NewRequest("GET", "/v1/linear/backlog?team=TEAM"+path, nil))
		return resp
	}
	if resp := backlog("&unassigned=1"); resp.Code != 200 || !strings.Contains(resp.Body.String(), `"identifier":"TEAM-3"`) ||
		strings.Contains(resp.Body.String(), "TEAM-4") || strings.Contains(resp.Body.String(), "Unassigned source") {
		t.Fatalf("unexpected backlog summary: %s", resp.Body)
	}
	if resp := backlog("&issue=TEAM-3"); resp.Code != 200 || !strings.Contains(resp.Body.String(), `"description":"Unassigned source"`) {
		t.Fatalf("missing backlog detail: %s", resp.Body)
	}
	if resp := backlog("&issue=TEAM-1"); resp.Code != http.StatusNotFound {
		t.Fatalf("backlog detail served an intake-only issue: %s", resp.Body)
	}
	if _, _, err := r.Store.CreateWorkstream(ctx, Workstream{ID: issue.Note, Title: issue.Title, Repo: "owner/repo", Base: "main"}); err != nil {
		t.Fatal(err)
	}
	// Model a moved workstream and its reserved origin without needing to run a builder.
	if _, err := r.Store.db.ExecContext(ctx, `INSERT INTO former_paths(old,id,files) VALUES(?,?,1);
		UPDATE workstreams SET id = 'delivery/first' WHERE id = 'inbox/linear/id-1';`, issue.Note, "delivery/first"); err != nil {
		t.Fatal(err)
	}
	if err := h.refreshLinearCatalog(ctx, r, cfg, []linearSourceIssue{{linearIssue: initial.Issues[1]}}); err != nil {
		t.Fatal(err)
	}
	linked := fetch()
	if got := linked.Issues[0]; got.Workstream != "delivery/first" || got.Ready != nil || got.State.Name != "Done" {
		t.Fatalf("closed, moved workstream link missing: %+v", got)
	}
	broken = true
	if err := h.pollLinear(ctx, r, cfg); err == nil {
		t.Fatal("partial GraphQL errors should fail the catalog refresh")
	}
	if got := fetch(); !got.SyncedAt.Equal(linked.SyncedAt) || len(got.Issues) != 4 {
		t.Fatalf("failed refresh replaced the last good catalog: %+v", got)
	}
}

func TestPhoneNotificationsArePrivateAndDeduplicated(t *testing.T) {
	r := &Runner{Store: openTestStore(t)}
	ctx := t.Context()
	if _, err := r.PutNote(ctx, NoteInput{ID: "pending", Kind: "TASK", Text: "Pending work"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.PutNote(ctx, NoteInput{ID: "pending/question", Kind: "QUESTION", Text: "Private decision text"}); err != nil {
		t.Fatal(err)
	}
	cfg := PushConfig{Server: "https://notify.example", Topic: "private", Token: "fixture", FabURL: "https://host.example.ts.net:8444"}
	var calls int
	h := hostHTTP{client: &http.Client{Transport: hostRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.String() != cfg.Server || req.Header.Get("Authorization") != "Bearer "+cfg.Token {
			t.Fatal("wrong notification destination or token")
		}
		var data map[string]string
		if err := json.NewDecoder(req.Body).Decode(&data); err != nil {
			t.Fatal(err)
		}
		if data["topic"] != cfg.Topic || data["click"] != cfg.FabURL || data["message"] != "One item awaits your decision" {
			t.Fatalf("unexpected notification: %v", data)
		}
		status := http.StatusOK
		if calls == 1 {
			status = http.StatusServiceUnavailable
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}}
	if err := h.notifyNeeds(ctx, r, cfg); err == nil {
		t.Fatal("a failed publish was not reported")
	}
	for range 2 {
		if err := h.notifyNeeds(ctx, r, cfg); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatalf("expected one retry and no duplicate, got %d calls", calls)
	}
}
