package fab

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/joho/godotenv"
)

type HostConfig struct {
	Subscriptions map[string]string
	Push          PushConfig
	Linear        LinearConfig
}

func LoadHostConfig(path string) (HostConfig, error) {
	var cfg HostConfig
	if path == "" {
		return cfg, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return cfg, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return cfg, errors.New("the host configuration must be an owner-only regular file")
	}
	meta, err := toml.DecodeFile(path, &cfg)
	if err != nil || len(meta.Undecoded()) > 0 {
		return cfg, fmt.Errorf("invalid host configuration or unknown settings in %s", path)
	}
	for scope, config := range cfg.Subscriptions {
		if scope == "" || strings.Trim(scope, "/") != scope || !filepath.IsAbs(config) {
			return cfg, errors.New("subscriptions require a workstream scope and an absolute Dagger config path")
		}
	}
	if err := cfg.Push.validate(); err != nil {
		return cfg, err
	}
	return cfg, cfg.Linear.validate()
}

// subscriptionEnv binds the most specific scope to its own Dagger OAuth store.
func subscriptionEnv(env []string, scopes map[string]string, workstream, workspace string) ([]string, error) {
	var scope string
	for candidate := range scopes {
		if len(candidate) > len(scope) && InScope(workstream, candidate) {
			scope = candidate
		}
	}
	if scope == "" {
		return env, nil
	}
	dotenv, err := godotenv.Read(filepath.Join(workspace, ".env"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("could not read the Dagger workspace .env for a subscription route")
	}
	for key := range dotenv {
		if providerEnv(key) {
			return nil, fmt.Errorf("remove %s from the Dagger workspace .env to use a scoped subscription", key)
		}
	}
	path := scopes[scope]
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("subscription for scope %s needs an owner-only Dagger config at %s", scope, path)
	}
	var cfg struct {
		LLM struct {
			DefaultProvider string `toml:"default_provider"`
			Providers       map[string]struct {
				Enabled   bool
				AuthType  string `toml:"auth_type"`
				AuthToken string `toml:"auth_token"`
				BaseURL   string `toml:"base_url"`
			}
		}
	}
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return nil, fmt.Errorf("invalid Dagger subscription config at %s", path)
	}
	if cfg.LLM.DefaultProvider != "openai-codex" && cfg.LLM.DefaultProvider != "anthropic" {
		return nil, errors.New("the Dagger subscription config needs a Codex or Claude default provider")
	}
	for name, provider := range cfg.LLM.Providers {
		if provider.Enabled && (provider.AuthType != "oauth" || provider.AuthToken == "" || provider.BaseURL != "" || (name != "openai-codex" && name != "anthropic")) {
			return nil, errors.New("workstream subscription routes accept only Dagger Codex and Claude OAuth providers")
		}
	}
	if !cfg.LLM.Providers[cfg.LLM.DefaultProvider].Enabled {
		return nil, errors.New("the default Dagger subscription provider must be enabled")
	}
	env = slices.DeleteFunc(slices.Clone(env), func(s string) bool {
		key, _, _ := strings.Cut(s, "=")
		return key == "DAGGER_CONFIG" || providerEnv(key)
	})
	return append(env, "DAGGER_CONFIG="+path), nil
}

func providerEnv(key string) bool {
	for _, prefix := range []string{"OPENAI_", "ANTHROPIC_", "OPENROUTER_", "GEMINI_", "COPILOT_", "LOCAL_"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// TailnetHandler is for a separate loopback listener behind Tailscale Serve.
// Keep the original listener for local clients and Dagger callbacks.
func TailnetHandler(next http.Handler, host, login string, devices ...string) (http.Handler, error) {
	if host == "" || login == "" {
		return nil, errors.New("tailnet access requires a host and Tailscale user login")
	}
	allowed := make(map[netip.Addr]bool, len(devices))
	v4 := netip.MustParsePrefix("100.64.0.0/10")
	v6 := netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	for _, device := range devices {
		ip, err := netip.ParseAddr(device)
		if err != nil || ip.Zone() != "" || (!v4.Contains(ip) && !v6.Contains(ip)) {
			return nil, errors.New("each tailnet device must be a Tailscale IP address")
		}
		allowed[ip] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		identity := r.Header.Values("Tailscale-User-Login")
		if err != nil || !net.ParseIP(ip).IsLoopback() || !strings.EqualFold(r.Host, host) ||
			len(identity) != 1 || identity[0] != login || len(r.Header.Values("Tailscale-Funnel-Request")) != 0 {
			http.Error(w, "Tailscale access denied", http.StatusForbidden)
			return
		}
		if len(allowed) > 0 {
			// HTTP Serve replaces this header with the authenticated peer address.
			forwarded := r.Header.Values("X-Forwarded-For")
			if len(forwarded) != 1 {
				http.Error(w, "Tailscale access denied", http.StatusForbidden)
				return
			}
			peer, err := netip.ParseAddr(forwarded[0])
			if err != nil || !allowed[peer] {
				http.Error(w, "Tailscale access denied", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	}), nil
}

const hostSchema = `
CREATE TABLE IF NOT EXISTS intake_receipts (id TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS attention_notifications (
	id TEXT PRIMARY KEY,
	sent_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS web_push_keys (
	origin TEXT PRIMARY KEY,
	public_key TEXT NOT NULL,
	private_key TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS web_push_subscriptions (
	origin TEXT NOT NULL,
	endpoint TEXT NOT NULL,
	subscription TEXT NOT NULL,
	seen TEXT NOT NULL DEFAULT '[]',
	PRIMARY KEY (origin, endpoint)
);
`

// submitIntake is create-only. The receipt outlives note edits and deletion.
func (r *Runner) submitIntake(ctx context.Context, input NoteInput) error {
	note, err := input.normalize()
	if err != nil {
		return err
	}
	tx, err := r.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	receipt, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO intake_receipts VALUES (?)", input.ID)
	if err != nil {
		return err
	}
	claimed, err := receipt.RowsAffected()
	if err != nil || claimed == 0 {
		return err
	}
	var existing int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM notes WHERE id = ?", input.ID).Scan(&existing); err == nil {
		return tx.Commit()
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := r.Store.recordNote(ctx, tx, input, note); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	r.publish()
	return nil
}

type hostHTTP struct {
	client *http.Client
}

func newHostHTTP() hostHTTP {
	return hostHTTP{&http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

func sourceLink(raw, host string) string {
	link, err := url.Parse(raw)
	if err != nil || link.Scheme != "https" || link.Host != host || link.User != nil {
		return ""
	}
	return link.String()
}

func quotedSource(text string) string {
	return "> " + strings.ReplaceAll(strings.TrimSpace(text), "\n", "\n> ")
}

func StartHostIntegrations(ctx context.Context, r *Runner, cfg HostConfig) func() {
	ctx, cancel := context.WithCancel(ctx)
	var work sync.WaitGroup
	client := newHostHTTP()
	start := func(name string, run func(context.Context) error) {
		work.Go(func() {
			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			for ctx.Err() == nil {
				if err := run(ctx); err != nil && ctx.Err() == nil {
					log.Printf("%s: %v", name, err)
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})
	}
	if cfg.Linear.APIKey != "" {
		r.linearCatalog.Store(&linearCatalog{})
		start("Linear intake", func(ctx context.Context) error { return client.pollLinear(ctx, r, cfg.Linear) })
	}
	if cfg.Push.Token != "" {
		start("phone notifications", func(ctx context.Context) error { return client.notifyNeeds(ctx, r, cfg.Push) })
	}
	if r.webPush != nil {
		start("web push", r.webPush.notifyNeeds)
	}
	return func() {
		cancel()
		work.Wait()
	}
}
