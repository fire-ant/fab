package fab

import (
	"context"
	"crypto/ecdh"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	webpush "github.com/SherClockHolmes/webpush-go"
)

type webPush struct {
	runner          *Runner
	origin          string
	public, private string
	client          webpush.HTTPClient
}

// WebPushHandler is mounted inside the owner-only Tailscale listener.
func (r *Runner) WebPushHandler(ctx context.Context, next http.Handler, host string) (http.Handler, error) {
	p := &webPush{runner: r, origin: "https://" + host, client: newHostHTTP().client}
	readKeys := func() error {
		return r.Store.db.QueryRowContext(ctx, "SELECT public_key, private_key FROM web_push_keys WHERE origin = ?", p.origin).
			Scan(&p.public, &p.private)
	}
	if err := readKeys(); errors.Is(err, sql.ErrNoRows) {
		private, public, err := webpush.GenerateVAPIDKeys()
		if err != nil {
			return nil, err
		}
		if _, err := r.Store.db.ExecContext(ctx, "INSERT OR IGNORE INTO web_push_keys VALUES (?, ?, ?)", p.origin, public, private); err != nil {
			return nil, err
		}
		if err := readKeys(); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	r.webPush = p
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/web-push", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]string{"publicKey": p.public})
	})
	mux.HandleFunc("POST /v1/web-push/{action}", p.update)
	mux.Handle("/", next)
	return mux, nil
}

func validPushEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" ||
		u.Path == "" || u.Path == "/" || len(raw) > 4096 {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return strings.HasSuffix(host, ".push.apple.com") ||
		host == "fcm.googleapis.com" || host == "updates.push.services.mozilla.com"
}

func validPushKeys(keys webpush.Keys) bool {
	auth, err := base64.RawURLEncoding.DecodeString(keys.Auth)
	if err != nil || len(auth) != 16 {
		return false
	}
	public, err := base64.RawURLEncoding.DecodeString(keys.P256dh)
	if err != nil {
		return false
	}
	_, err = ecdh.P256().NewPublicKey(public)
	return err == nil
}

func (p *webPush) update(w http.ResponseWriter, r *http.Request) {
	if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != p.origin {
		httpError(w, http.StatusForbidden, errors.New("web push requires the Fab web app origin"))
		return
	}
	ctx, db := r.Context(), p.runner.Store.db
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var sub webpush.Subscription
	if !readBody(w, r, &sub) {
		return
	}
	if !validPushEndpoint(sub.Endpoint) {
		httpError(w, http.StatusBadRequest, errors.New("unsupported push service endpoint"))
		return
	}
	var err error
	switch r.PathValue("action") {
	case "subscribe":
		if !validPushKeys(sub.Keys) {
			httpError(w, http.StatusBadRequest, errors.New("invalid push subscription keys"))
			return
		}
		data, _ := json.Marshal(sub)
		_, err = db.ExecContext(ctx, `INSERT INTO web_push_subscriptions (origin, endpoint, subscription)
			VALUES (?, ?, ?) ON CONFLICT (origin, endpoint) DO UPDATE SET subscription = excluded.subscription, seen = '[]'
			WHERE web_push_subscriptions.subscription <> excluded.subscription`, p.origin, sub.Endpoint, string(data))
	case "unsubscribe":
		_, err = db.ExecContext(ctx, "DELETE FROM web_push_subscriptions WHERE origin = ? AND endpoint = ?", p.origin, sub.Endpoint)
	case "test":
		var stored string
		err = db.QueryRowContext(ctx, "SELECT subscription FROM web_push_subscriptions WHERE origin = ? AND endpoint = ?", p.origin, sub.Endpoint).Scan(&stored)
		if errors.Is(err, sql.ErrNoRows) {
			storeError(w, ErrNotFound)
			return
		}
		if err == nil {
			needs, err := p.runner.attentionNeeds(ctx)
			if err != nil {
				storeError(w, err)
				return
			}
			if err := p.send(ctx, stored, p.payload("Fab test", "Notifications are working on this device.", "/#needs-you", len(needs)), "fab-test"); err != nil {
				httpError(w, http.StatusBadGateway, err)
				return
			}
		}
	default:
		storeError(w, ErrNotFound)
		return
	}
	if err != nil {
		storeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var errPushExpired = errors.New("web push subscription expired")

func (p *webPush) send(ctx context.Context, stored string, payload []byte, topic string) error {
	var sub webpush.Subscription
	if err := json.Unmarshal([]byte(stored), &sub); err != nil || !validPushEndpoint(sub.Endpoint) {
		return errors.New("invalid stored web push subscription")
	}
	resp, err := webpush.SendNotificationWithContext(ctx, payload, &sub, &webpush.Options{
		HTTPClient: p.client, Subscriber: p.origin, VAPIDPublicKey: p.public, VAPIDPrivateKey: p.private,
		TTL: 3600, Topic: base64.RawURLEncoding.EncodeToString([]byte(topic)),
	})
	if err != nil {
		return errors.New("could not contact the web push service")
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusGone || resp.StatusCode == http.StatusNotFound:
		_, err := p.runner.Store.db.ExecContext(ctx, "DELETE FROM web_push_subscriptions WHERE origin = ? AND endpoint = ? AND subscription = ?", p.origin, sub.Endpoint, stored)
		return errors.Join(errPushExpired, err)
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	default:
		return fmt.Errorf("web push service returned HTTP %d", resp.StatusCode)
	}
}

func (p *webPush) payload(title, body, path string, count int) []byte {
	// Modern Safari handles this envelope directly. The service worker
	// displays the same envelope in browsers using standard PushEvents.
	data, _ := json.Marshal(map[string]any{
		"web_push": 8030,
		"notification": map[string]string{
			"title": title, "body": body, "navigate": p.origin + path, "app_badge": strconv.Itoa(count),
		},
	})
	return data
}

func attentionDestination(needs []Need) string {
	if len(needs) != 1 {
		return "/#needs-you"
	}
	need := needs[0]
	if session, chief := strings.CutPrefix(need.WS, chiefPrefix); chief {
		if id, _, ok := strings.Cut(session, "-"); ok && id != "" {
			return (&url.URL{Path: "/conversations/" + id}).String()
		}
		return "/#needs-you"
	}
	path := "/"
	if need.WS != "" {
		path = "/ws/" + need.WS
	}
	return (&url.URL{Path: path, Fragment: "answer-" + need.ID}).String()
}

func (p *webPush) notifyNeeds(ctx context.Context) error {
	db := p.runner.Store.db
	type delivery struct{ endpoint, subscription, seen string }
	rows, err := db.QueryContext(ctx, "SELECT endpoint, subscription, seen FROM web_push_subscriptions WHERE origin = ?", p.origin)
	if err != nil {
		return err
	}
	var batch []delivery
	for rows.Next() {
		var d delivery
		if err := rows.Scan(&d.endpoint, &d.subscription, &d.seen); err != nil {
			rows.Close()
			return err
		}
		batch = append(batch, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(batch) == 0 {
		return err
	}
	needs, err := p.runner.attentionNeeds(ctx)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(needs))
	for _, need := range needs {
		keys = append(keys, attentionKey(need))
	}
	seen, _ := json.Marshal(keys)
	var failure error
	for _, d := range batch {
		if d.seen == string(seen) {
			continue
		}
		var old []string
		if err := json.Unmarshal([]byte(d.seen), &old); err != nil {
			failure = errors.Join(failure, err)
			continue
		}
		var added []Need
		for i, key := range keys {
			if !slices.Contains(old, key) {
				added = append(added, needs[i])
			}
		}
		if len(added) > 0 {
			body := "One item awaits your decision"
			if len(added) > 1 {
				body = fmt.Sprintf("%d items await your decision", len(added))
			}
			err := p.send(ctx, d.subscription, p.payload("Fab needs you", body, attentionDestination(added), len(needs)), "fab-attention")
			if err != nil {
				if !errors.Is(err, errPushExpired) {
					failure = errors.Join(failure, err)
				}
				continue
			}
		}
		_, err := db.ExecContext(ctx, "UPDATE web_push_subscriptions SET seen = ? WHERE origin = ? AND endpoint = ? AND subscription = ?",
			string(seen), p.origin, d.endpoint, d.subscription)
		failure = errors.Join(failure, err)
	}
	return failure
}
