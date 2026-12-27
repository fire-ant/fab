package fab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

type PushConfig struct {
	Server string
	Topic  string
	Token  string
	FabURL string `toml:"fab_url"`
}

var ntfyTopic = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (cfg PushConfig) validate() error {
	if cfg == (PushConfig{}) {
		return nil
	}
	server, err := url.Parse(cfg.Server)
	if err != nil || server.Scheme != "https" || server.Hostname() == "" || server.User != nil ||
		(server.Path != "/" && server.Path != "") || server.RawQuery != "" || server.Fragment != "" ||
		!ntfyTopic.MatchString(cfg.Topic) || cfg.Token == "" {
		return errors.New("push requires an HTTPS ntfy server root, private topic and publish token")
	}
	fabURL, err := url.Parse(cfg.FabURL)
	if err != nil || fabURL.Scheme != "https" || !strings.HasSuffix(fabURL.Hostname(), ".ts.net") || fabURL.User != nil {
		return errors.New("push.fab_url must be an HTTPS Tailscale Serve URL")
	}
	return nil
}

func (r *Runner) attentionNeeds(ctx context.Context) ([]Need, error) {
	questions, err := r.Store.Questions(ctx, "", true)
	if err != nil {
		return nil, err
	}
	prompts, err := r.Store.Prompts(ctx, PromptQuery{Pending: true})
	if err != nil {
		return nil, err
	}
	index, err := r.Store.NoteIndex(ctx)
	if err != nil {
		return nil, err
	}
	urgent, other := index.Needs(questions, prompts)
	return slices.Concat(urgent, other), nil
}

func attentionKey(need Need) string {
	key := need.Kind + ":" + need.ID + ":" + need.At.UTC().Format(timeFormat)
	if need.Note != nil {
		key += fmt.Sprintf(":%d", need.Note.Rev)
	}
	return key
}

// Send only a count and a link. Fab keeps the questions and inputs private.
func (h hostHTTP) notifyNeeds(ctx context.Context, r *Runner, cfg PushConfig) error {
	needs, err := r.attentionNeeds(ctx)
	if err != nil {
		return err
	}
	var pending []string
	for _, need := range needs {
		key := attentionKey(need)
		var found int
		if err := r.Store.db.QueryRowContext(ctx, "SELECT count(*) FROM attention_notifications WHERE id = ?", key).Scan(&found); err != nil {
			return err
		}
		if found == 0 {
			pending = append(pending, key)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	message := "One item awaits your decision"
	if len(pending) != 1 {
		message = fmt.Sprintf("%d items await your decision", len(pending))
	}
	data, err := json.Marshal(map[string]string{"topic": cfg.Topic, "title": "Fab needs you", "message": message, "click": cfg.FabURL})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Server, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ntfy publish returned HTTP %d", resp.StatusCode)
	}

	tx, err := r.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, key := range pending {
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO attention_notifications VALUES (?, ?)", key, time.Now().UTC().Format(timeFormat)); err != nil {
			return err
		}
	}
	return tx.Commit()
}
