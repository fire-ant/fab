package fab

import (
	"context"
	"encoding/json"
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
	h := hostHTTP{client: &http.Client{Transport: hostRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "lin_api_fixture" {
			t.Fatal("Linear authentication header is missing")
		}
		var in struct {
			Query     string
			Variables struct {
				Filter json.RawMessage
				After  *string
			}
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			t.Fatal(err)
		}
		body := `{"data":{"viewer":{"id":"viewer"}}}`
		if strings.Contains(in.Query, "issues(") {
			pages++
			if !strings.Contains(string(in.Variables.Filter), `"or":[{"assignee":{"id":{"eq":"viewer"}}},{"labels":{"name":{"eq":"Eligible"}},"team":{"key":{"in":["TEAM"]}}}]`) {
				t.Fatalf("unexpected Linear filter: %s", in.Variables.Filter)
			}
			switch pages {
			case 1:
				if in.Variables.After != nil {
					t.Fatalf("first page sent a cursor: %q", *in.Variables.After)
				}
				body = `{"data":{"issues":{"nodes":[{"id":"id-1","identifier":"TEAM-1","title":"First","url":"https://linear.app/example/issue/TEAM-1"}],"pageInfo":{"endCursor":"cursor1","hasNextPage":true}}}}`
			case 2:
				if in.Variables.After == nil || *in.Variables.After != "cursor1" {
					t.Fatal("second page did not use the returned cursor")
				}
				body = `{"data":{"issues":{"nodes":[{"id":"id-2","identifier":"TEAM-2","title":"Second","url":"https://linear.app/example/issue/TEAM-2"}],"pageInfo":{"hasNextPage":false}}}}`
			default:
				t.Fatal("unexpected pagination request")
			}
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
	r := &Runner{Store: openTestStore(t)}
	if err := h.pollLinear(t.Context(), r, LinearConfig{APIKey: "lin_api_fixture", Teams: []string{"TEAM"}, Label: "Eligible"}); err != nil {
		t.Fatal(err)
	}
	index, err := r.Store.NoteIndex(t.Context())
	if err != nil || !index.Ready("inbox/linear/id-1") || !index.Ready("inbox/linear/id-2") {
		t.Fatalf("expected both pages in the ready queue: %v", err)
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
