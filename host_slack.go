package fab

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

var intakeEventID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ServeSlackIntake accepts events from an authorized local publisher. The
// publisher applies workspace and account filters before forwarding events.
func ServeSlackIntake(path string, r *Runner) (func(), error) {
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(path) || !dir.IsDir() || dir.Mode().Perm()&0077 != 0 {
		return nil, errors.New("the Slack socket needs an absolute path in an owner-only directory")
	}
	existing, err := os.Lstat(path)
	if err == nil && existing.Mode()&os.ModeSocket != 0 {
		conn, dialErr := net.DialTimeout("unix", path, time.Second)
		if dialErr == nil {
			conn.Close()
		} else if errors.Is(dialErr, syscall.ECONNREFUSED) {
			if err := os.Remove(path); err != nil {
				return nil, err
			}
		}
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	srv := &http.Server{
		Handler:           r.slackIntakeHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       15 * time.Second,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("Slack intake socket: %v", err)
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			srv.Close()
		}
		<-done
	}, nil
}

func (r *Runner) slackIntakeHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/slack/events", func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Origin") != "" {
			http.Error(w, "local bridge requests only", http.StatusForbidden)
			return
		}
		var event struct{ ID, Kind, Text, URL string }
		body := json.NewDecoder(http.MaxBytesReader(w, req.Body, 128<<10))
		if err := body.Decode(&event); err != nil || body.Decode(new(any)) != io.EOF ||
			!intakeEventID.MatchString(event.ID) || strings.TrimSpace(event.Text) == "" {
			http.Error(w, "invalid Slack event", http.StatusBadRequest)
			return
		}
		var title string
		switch event.Kind {
		case "owner_dm":
			title = "Slack DM from the owner"
		case "owner_mention":
			title = "Slack mention of the owner"
		default:
			http.Error(w, "unsupported Slack event kind", http.StatusBadRequest)
			return
		}
		text := title + "\n\n" + quotedSource(event.Text)
		if event.URL != "" {
			link := sourceLink(event.URL, "app.slack.com")
			if link == "" {
				http.Error(w, "invalid Slack message URL", http.StatusBadRequest)
				return
			}
			text += "\n\nSlack message: " + link
		}
		if err := r.submitIntake(req.Context(), NoteInput{
			ID: "inbox/slack/" + event.ID, Kind: "TASK", Text: text, Labels: []string{"slack-intake"},
		}); err != nil {
			log.Printf("Slack intake: %v", err)
			http.Error(w, "could not store Slack event", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}
