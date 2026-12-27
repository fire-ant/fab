package fab

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	webpush "github.com/SherClockHolmes/webpush-go"
)

func TestWebPushRegistrationAndDelivery(t *testing.T) {
	ctx := t.Context()
	r := &Runner{Store: openTestStore(t)}
	const host = "fab.example.ts.net:8444"
	handler, err := r.WebPushHandler(ctx, http.NotFoundHandler(), host)
	if err != nil {
		t.Fatal(err)
	}
	p := r.webPush
	if _, err := r.WebPushHandler(ctx, http.NotFoundHandler(), host); err != nil || r.webPush.public != p.public || r.webPush.private != p.private {
		t.Fatalf("web push application keys did not survive reopening the handler: %v", err)
	}
	_, clientKey, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	sub := webpush.Subscription{Endpoint: "https://web.push.apple.com/private-id", Keys: webpush.Keys{
		Auth: base64.RawURLEncoding.EncodeToString(make([]byte, 16)), P256dh: clientKey,
	}}
	post := func(action, origin string, sub webpush.Subscription) int {
		t.Helper()
		body, _ := json.Marshal(sub)
		req := httptest.NewRequest(http.MethodPost, "https://"+host+"/v1/web-push/"+action, strings.NewReader(string(body)))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}
	if got := post("subscribe", "https://another.example", sub); got != http.StatusForbidden {
		t.Fatalf("cross-origin registration returned %d", got)
	}
	bad := sub
	bad.Endpoint = "https://web.push.apple.com@127.0.0.1/private-id"
	if got := post("subscribe", "https://"+host, bad); got != http.StatusBadRequest {
		t.Fatalf("registration with an arbitrary endpoint returned %d", got)
	}
	if got := post("subscribe", "https://"+host, sub); got != http.StatusNoContent {
		t.Fatalf("registration returned %d", got)
	}
	sends, providerStatus := 0, http.StatusCreated
	p.client = &http.Client{Transport: hostRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		sends++
		if req.URL.String() != sub.Endpoint || req.Header.Get("Content-Encoding") != "aes128gcm" || req.Header.Get("Authorization") == "" {
			t.Fatal("expected encrypted, authenticated Web Push to the registered endpoint")
		}
		topic, err := base64.RawURLEncoding.DecodeString(req.Header.Get("Topic"))
		if err != nil || string(topic) != "fab-attention" {
			t.Fatalf("invalid Web Push grouping header: %v", err)
		}
		return &http.Response{StatusCode: providerStatus, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	if _, err := r.PutNote(ctx, NoteInput{ID: "work", Kind: "TASK", Text: "Review changes"}); err != nil {
		t.Fatal(err)
	}
	question := func(id string) {
		t.Helper()
		if _, err := r.PutNote(ctx, NoteInput{ID: "work/" + id, Kind: "QUESTION", Text: "Private decision"}); err != nil {
			t.Fatal(err)
		}
	}
	question("first")
	if err := p.notifyNeeds(ctx); err != nil || sends != 1 {
		t.Fatalf("initial notification: sends %d, error %v", sends, err)
	}
	if got := post("subscribe", "https://"+host, sub); got != http.StatusNoContent {
		t.Fatalf("idempotent registration returned %d", got)
	}
	if err := p.notifyNeeds(ctx); err != nil || sends != 1 {
		t.Fatalf("duplicate notification: sends %d, error %v", sends, err)
	}
	question("second")
	providerStatus = http.StatusGone
	if err := p.notifyNeeds(ctx); err != nil || sends != 2 {
		t.Fatalf("expired subscription: sends %d, error %v", sends, err)
	}
	if got := post("test", "https://"+host, sub); got != http.StatusNotFound {
		t.Fatalf("test for an expired subscription returned %d", got)
	}
}

func TestWebPushReviewDestination(t *testing.T) {
	for _, tc := range []struct {
		needs []Need
		want  string
	}{
		{nil, "/#needs-you"},
		{[]Need{{ID: "scope/note"}}, "/#answer-scope/note"},
		{[]Need{{WS: "fab/build", ID: "fab/build:Q-1"}}, "/ws/fab/build#answer-fab/build:Q-1"},
		{[]Need{{WS: "chief@THREAD-3", ID: "secret"}}, "/conversations/THREAD"},
	} {
		if got := attentionDestination(tc.needs); got != tc.want {
			t.Fatalf("got %q, want %q", got, tc.want)
		}
	}
	p := &webPush{origin: "https://fab.example.ts.net:8444"}
	payload := string(p.payload("Fab needs you", "One item awaits your decision", "/#needs-you", 3))
	for _, field := range []string{`"web_push":8030`, `"app_badge":"3"`, `"navigate":"https://fab.example.ts.net:8444/#needs-you"`} {
		if !strings.Contains(payload, field) {
			t.Fatalf("missing %s in payload", field)
		}
	}
}
